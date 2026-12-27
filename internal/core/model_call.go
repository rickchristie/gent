package gent

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/rickchristie/gent/internal/modelcontext"
)

// GenerateModelStream executes a logical operation with the registered model role. A saved
// response is reused before lookup, even if the binding has changed or no longer exists.
// Hooks finish before dispatch. The adapter receives the effective options and messages.
// Completion waits for the provider and recorded history, even if a reader stops early.
func (execCtx *ExecutionContext) GenerateModelStream(
	modelId string, call ModelCall, request *ModelCallRequest, chains ...ToolChain,
) (Stream, error) {
	return GenerateConfiguredStream(execCtx, modelId, call, request, nil, chains...)
}

// GenerateConfiguredStream lets ReAct apply the bound model's defaults and output controls
// after replay. A saved operation needs neither a binding nor another Configure call.
func GenerateConfiguredStream(
	execCtx *ExecutionContext, modelId string, call ModelCall, request *ModelCallRequest,
	configure func(SamplingParams) error, chains ...ToolChain,
) (Stream, error) {
	return generateConfiguredStream(execCtx, modelId, call, request, configure, nil, chains...)
}

// observe receives the effective request after preparation and Hooks. Compaction uses it
// to grant coverage only when the intended history actually reached the model boundary.
func generateConfiguredStream(
	execCtx *ExecutionContext, modelId string, call ModelCall, request *ModelCallRequest,
	configure func(SamplingParams) error, observe func(*ModelCallRequest), chains ...ToolChain,
) (Stream, error) {
	if err := execCtx.RecordingError(); err != nil {
		return nil, err
	}
	var err error
	call.Id, err = execCtx.modelCallId(call.Id)
	if err != nil {
		return nil, err
	}
	stream, err := execCtx.replayModelCall(call.Id)
	if err != nil {
		return nil, err
	}
	if stream != nil {
		execCtx.trackStream(stream.(*streamBuffer))
		return stream, nil
	}
	model, progress, err := execCtx.config.Runtime.resolve(execCtx, modelId, call.Id)
	if err != nil {
		return nil, err
	}
	if configure != nil {
		if err := configure(DefaultSamplingParams(model)); err != nil {
			return nil, err
		}
	}
	if call.Model == "" {
		if named, ok := model.(interface{ ModelName() string }); ok {
			call.Model = named.ModelName()
		}
	}
	if call.Provider == "" {
		if provider, ok := model.(interface{ Provider() string }); ok {
			call.Provider = provider.Provider()
		}
	}
	if request.Options.Model == "" {
		request.Options.Model = call.Model
	}
	execCtx.run.mu.RLock()
	request.SelectionRevision = execCtx.run.working.Revision
	request.ActiveEntryIds = append([]EntryId(nil), execCtx.active...)
	execCtx.run.mu.RUnlock()
	var chain ToolChain
	if len(chains) > 1 {
		return nil, errors.New("gent: model call accepts at most one tool chain")
	}
	if len(chains) == 1 {
		chain = chains[0]
	}
	prepared := *request
	prepared.Options.SteeringMessages = execCtx.SteeringMessages()
	request, err = model.PrepareRequest(execCtx, &prepared, chain)
	if err != nil {
		return nil, err
	}
	if request == nil {
		return nil, errors.New("gent: model preparation returned no request")
	}
	// Only a mutable request hook needs an independent data tree. Without one, adapters read the
	// owned parts directly and the recorder captures the effective request in serialized evidence.
	if execCtx.hasModelRequestHooks() {
		request, err = cloneOwned(execCtx.Codecs(), request)
		if err != nil {
			return nil, execCtx.stopRecording(err)
		}
	}
	expectedOutput, err := captureOutputControls(request.Options)
	if err != nil {
		return nil, err
	}
	before := execCtx.PublishBeforeModelCall(call.Model, request, WithModelCallId(call.Id),
		WithModelStream(call.StreamId, call.StreamTopicId), WithModelCallSource(call.Source),
		WithModelProvider(call.Provider))
	// A physical retry may reuse the logical call ID within the same worker attempt.
	// Its preview must have a new identity; saved replay keeps this identity unchanged.
	messagePrefix := before.ContextId + ":message:" + randomIdentity() + ":"
	if err := execCtx.RecordingError(); err != nil {
		return nil, err
	}
	// The hook transfers its request on return. Recorded evidence is already encoded; a second
	// deep copy would only protect against a prohibited later edit by the hook.
	request = before.Request
	if observe != nil {
		observe(request)
	}
	if err := checkOutputControls(expectedOutput, request.Options); err != nil {
		return nil, err
	}
	if err := validateRequestGroups(request); err != nil {
		return nil, err
	}
	if err := execCtx.Context().Err(); err != nil {
		return nil, err
	}
	files := execCtx.attachments(true)
	dispatch, err := files.request(request)
	if err != nil {
		return nil, fmt.Errorf("gent: prepare attachments for model call %q: %w", call.Id, err)
	}
	providerCtx, cancel := context.WithCancel(execCtx.Context())
	providerCtx = modelcontext.WithRecorder(providerCtx, func(evidence map[string]any) error {
		evidence["model_call_id"] = before.ModelCallId
		execCtx.PublishCommonEvent("gent:media_prepared", "Prepared media for model input.", evidence)
		return execCtx.RecordingError()
	})
	producerDone, err := execCtx.trackProducer()
	if err != nil {
		cancel()
		return nil, err
	}
	// The before event owns the effective request. Both it and the completed response have
	// already passed file storage. Publishing the pair must not open those files again.
	publishResponse := func(response *ModelCallResponse, elapsed time.Duration, cause error) {
		opts := modelCallEventOptions{modelCallId: before.ModelCallId, streamId: before.StreamId,
			streamTopicId: before.StreamTopicId, source: before.Source, provider: before.Provider}
		event := newAfterModelCallEvent(before.Model, request, response, elapsed, cause, opts)
		execCtx.publishConfigured(event, publication{iteration: &before.Iteration, progress: progress})
	}
	provider, err := model.GenerateContentStream(providerCtx, dispatch)
	if err != nil {
		producerDone()
		cancel()
		publishResponse(nil, 0, err)
		return nil, errors.Join(err, execCtx.RecordingError())
	}
	if provider == nil {
		producerDone()
		cancel()
		err := errors.New("gent: model adapter returned a nil stream")
		publishResponse(nil, 0, err)
		return nil, errors.Join(err, execCtx.RecordingError())
	}
	output := newStreamBufferWithClose(func() { cancel(); provider.Close() })
	execCtx.trackStream(output)
	started := time.Now()
	go func() {
		defer producerDone()
		defer cancel()
		var recordingErr error
		// A native continuation can include files from the dispatched request. Carry only
		// their descriptors across the response boundary, never the request's read buffer.
		saved := execCtx.attachments(false)
		var progressFiles attachmentPass
		saved.known, saved.lengths = files.known, files.lengths
		files.read = nil
		for chunk := range provider.Chunks() {
			if recordingErr == nil {
				chunk.Content, _, recordingErr = saved.parts(chunk.Content)
			}
			if recordingErr == nil {
				recordingErr = validateAssistantParts(chunk.Content, true)
			}
			if recordingErr == nil && len(chunk.SourceMessageIds) != 0 {
				recordingErr = errors.New("gent: provider progress cannot publish accepted source links")
			}
			if recordingErr == nil {
				progressFiles.preview(chunk.Content)
				// Scoping needs a separate item wrapper. The producer retains its local identities.
				chunk = cloneStreamChunk(chunk)
				for _, part := range chunk.Content {
					if item, ok := part.(*AssistantContent); ok {
						item.MessageId = scopedMessageId(messagePrefix, item.MessageId)
					}
				}
				recordingErr = execCtx.emitChunk(&chunk, before)
			}
			if recordingErr != nil {
				cancel()
				provider.Close()
				continue
			}
			output.Send(chunk)
		}

		response, providerErr := provider.Response()
		if response != nil && recordingErr == nil {
			saved.previews = progressFiles.previews
			response, recordingErr = saved.response(response)
			if recordingErr == nil {
				response, recordingErr = cloneOwned(execCtx.Codecs(), response)
			}
			if recordingErr == nil {
				recordingErr = scopeResponseMessages(before, messagePrefix, response)
			}
		}
		if recordingErr == nil {
			publishResponse(response, time.Since(started), providerErr)
			recordingErr = execCtx.RecordingError()
		}
		if recordingErr != nil {
			// Partial provider output can also fail local validation or evidence capture. Keep
			// both causes; the secondary failure must not hide the provider operation failure.
			output.Complete(nil, fmt.Errorf(
				"gent: model stream/response for call %q in run %q turn %q context %q: %w",
				before.ModelCallId, execCtx.RunId(), execCtx.TurnId(), before.ContextId,
				errors.Join(providerErr, recordingErr)))
			return
		}
		output.Complete(response, providerErr)
	}()
	return output, nil
}

func (execCtx *ExecutionContext) hasModelRequestHooks() bool {
	return execCtx.config.Hooks != nil && execCtx.config.Hooks.BeforeModelCall != nil
}

func scopedMessageId(prefix, local string) string {
	if local == "" {
		local = "message:0"
	}
	return prefix + local
}

func scopeResponseMessages(
	call *BeforeModelCallEvent, prefix string, response *ModelCallResponse,
) error {
	for index, choice := range response.Choices {
		if choice == nil {
			return fmt.Errorf("gent: model choice %d is nil", index)
		}
		if err := choice.ValidateCompletion(); err != nil {
			return fmt.Errorf("gent: model call %q choice %d: %w", call.ModelCallId, index, err)
		}
		for _, part := range choice.Parts {
			if item, ok := part.(*AssistantContent); ok {
				item.MessageId = scopedMessageId(prefix, item.MessageId)
			}
		}
		if source := choice.CandidateSource; source != nil {
			source.ModelCallId, source.StreamId = call.ModelCallId, call.StreamId
			source.StreamTopicId = call.StreamTopicId
			for i, id := range source.MessageIds {
				source.MessageIds[i] = scopedMessageId(prefix, id)
			}
		}
	}
	return nil
}
