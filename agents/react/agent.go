package react

import (
	"fmt"
	"strings"

	"github.com/rickchristie/gent"
	agentutil "github.com/rickchristie/gent/agents"
	core "github.com/rickchristie/gent/internal/core"
	"github.com/rickchristie/gent/toolchain"
)

// ----------------------------------------------------------------------------
// Agent - ReAct Loop Implementation
// ----------------------------------------------------------------------------

// Agent sends native tool definitions, executes calls, and validates final assistant content.
// Requests contain the caller-authored Task and active history. Tools remain structured
// definitions; output controls come from Output.Configure, independently of prompt text.
type Agent[T any] struct {
	modelId                string
	reminderWrapper        func(string) string
	output                 gent.Output[T]
	options                *gent.CallOptions
	repetitionConfig       agentutil.RepetitionConfig
	maxResponseChars       int
	responseTooLongMessage string
}

// NewLoop uses the specified Runtime binding for new model calls. The same loop can run
// with different bindings. Accepted responses and their original usage survive a change.
func NewLoop[T any](modelId string, out gent.Output[T]) *Agent[T] {
	return &Agent[T]{modelId: modelId, output: out,
		reminderWrapper:        DefaultReminderWrapper,
		repetitionConfig:       agentutil.DefaultRepetitionConfig(),
		maxResponseChars:       agentutil.DefaultMaxResponseChars,
		responseTooLongMessage: agentutil.DefaultResponseTooLongMessage}
}

func (r *Agent[T]) Output() gent.Output[T] { return r.output }

var noTools gent.ToolChain = toolchain.New()

func (r *Agent[T]) tools(execCtx *gent.ExecutionContext) gent.ToolChain {
	if execCtx.Config().ToolChain == nil {
		return noTools
	}
	return execCtx.Config().ToolChain
}

// DefaultReminderWrapper marks a response length or repetition reminder for the model.
func DefaultReminderWrapper(message string) string {
	return "<system_error>\n" + message + "\n</system_error>"
}

// WithReminderWrapper wraps the selected reminder after filtering and substitution.
// Return message unchanged to omit the tags. Preserve its information. A blank result
// stops the attempt. Configure the loop before use and supply a deterministic function
// safe for concurrent calls. Recovery reuses accepted messages without calling it again.
func (r *Agent[T]) WithReminderWrapper(wrap func(message string) string) *Agent[T] {
	if wrap == nil {
		panic("gent: nil reminder wrapper")
	}
	r.reminderWrapper = wrap
	return r
}

// WithRepetitionConfig sets the streaming repetition detection
// configuration. See [agentutil.RepetitionConfig] for available options.
// Default: [agentutil.DefaultRepetitionConfig] (enabled, block size 400,
// threshold 3).
func (r *Agent[T]) WithRepetitionConfig(
	cfg agentutil.RepetitionConfig,
) *Agent[T] {
	r.repetitionConfig = cfg
	return r
}

// WithMaxResponseChars sets the maximum characters allowed in a single model response.
// When exceeded, the stream is cancelled and the accumulated content is inspected for
// repetition. If repetition is detected, the loop recovery path runs. If not, a "too long"
// reminder is injected instead. Default: [agentutil.DefaultMaxResponseChars] (16000).
// Set to 0 to disable.
func (r *Agent[T]) WithMaxResponseChars(n int) *Agent[T] {
	r.maxResponseChars = n
	return r
}

// WithResponseTooLongMessage sets the message injected when a response exceeds
// MaxResponseChars but is NOT a repetition loop.
// Default: [agentutil.DefaultResponseTooLongMessage].
func (r *Agent[T]) WithResponseTooLongMessage(msg string) *Agent[T] {
	r.responseTooLongMessage = msg
	return r
}

// WithCallOptions resolves the supplied functions once into reusable configuration. The saved
// effective request therefore uses the same option values.
func (r *Agent[T]) WithCallOptions(options ...gent.CallOption) *Agent[T] {
	resolved := gent.NewModelCallRequest(nil).Options
	for _, option := range options {
		option(&resolved)
	}
	r.options = &resolved
	return r
}

// next reuses a saved response or calls the model, then executes native tools or validates an
// answer. Tool calls take priority: results must be observed before the agent can finish.
func (r *Agent[T]) next(execCtx *gent.ExecutionContext) (*gent.AgentLoopResult, error) {
	frame, err := r.loadFrame(execCtx)
	if err != nil {
		return nil, err
	}

	if frame.Response == nil {
		messages, err := r.buildMessages(execCtx)
		if err != nil {
			return nil, err
		}
		streamId := fmt.Sprintf("iter-%d", execCtx.Iteration())
		response, repetition, err := r.callModel(execCtx, streamId, "llm-response", messages)
		if err != nil {
			return nil, fmt.Errorf("model call failed: %w", err)
		}
		frame.Response, frame.Repetition = response, repetition
		execCtx.ReleaseRequiredRecords()
		if err := saveFrame(execCtx, frame); err != nil {
			return nil, err
		}
	}
	return r.nextNative(execCtx, frame)
}

func (r *Agent[T]) handleResponseTooLong(
	execCtx *gent.ExecutionContext,
	response *gent.ModelCallResponse,
) (*gent.AgentLoopResult, error) {
	return r.appendReminder(execCtx, response, "Response exceeded max length",
		r.responseTooLongMessage)
}

// handleRepetition processes a detected repetition loop. For RepetitionRecover, it
// increments stats, expires the poisoned response, and injects a recovery reminder.
// For RepetitionTerminate, it returns a fatal error.
func (r *Agent[T]) handleRepetition(
	execCtx *gent.ExecutionContext,
	response *gent.ModelCallResponse, rep *agentutil.RepetitionResult,
) (*gent.AgentLoopResult, error) {
	// Update stats.
	execCtx.Stats().IncrCounter(gent.SCRepetitionLoopTotal, 1)
	execCtx.Stats().IncrGauge(gent.SGRepetitionLoopConsecutive, 1)

	if r.repetitionConfig.Action == agentutil.RepetitionTerminate {
		return nil, fmt.Errorf("model call failed: %w", rep.Err)
	}

	// Recover: build the reminder message.
	cfg := r.repetitionConfig
	filtered := ""
	if cfg.Filter != nil && rep.RepeatedBlock != "" {
		filtered = cfg.Filter(rep.RepeatedBlock, cfg.PoisonKeywords)
	}

	count := execCtx.Stats().GetGauge(gent.SGRepetitionLoopConsecutive)
	var reminderText string
	if filtered != "" {
		reminderText = cfg.RecoverMessage
		reminderText = strings.Replace(reminderText, "{block}", filtered, 1)
		reminderText = strings.Replace(
			reminderText, "{count}",
			fmt.Sprintf("%d", int(count)), 1,
		)
	} else {
		reminderText = cfg.RecoverPoisonedMessage
	}
	return r.appendReminder(execCtx, response, "Repetition loop detected", reminderText)
}

func (r *Agent[T]) appendReminder(execCtx *gent.ExecutionContext, response *gent.ModelCallResponse,
	reason, message string,
) (*gent.AgentLoopResult, error) {
	// Validate before changing history. Only the rendered reminder survives the next iteration.
	reminder := r.reminderWrapper(message)
	if strings.TrimSpace(reminder) == "" {
		return nil, fmt.Errorf("gent: ReAct reminder wrapper returned blank text for %q", reason)
	}
	// Extract raw response content for the expired iteration.
	responseContent := ""
	if response != nil && len(response.Choices) > 0 {
		responseContent = gent.ContentText(response.Choices[0].CandidateContent())
	}

	// 1. Expired record with the truncated response (debugging only).
	expiredIter := r.buildIteration(responseContent, reason)
	expiredIter.ExpireAfterIteration = max(execCtx.Iteration(), 1)
	if err := execCtx.AppendRecord(expiredIter, true); err != nil {
		return nil, err
	}

	// 2. Recovery reminder (persists in scratchpad).
	reminderIter := &gent.HistoryEntry{
		Origin: gent.RecordSystemInjected,
		Messages: []*gent.MessageContent{{
			Role:  gent.ChatMessageTypeHuman,
			Parts: []gent.ContentPart{gent.TextContent{Text: reminder}},
		}},
	}
	if err := execCtx.AppendRecord(reminderIter, true); err != nil {
		return nil, err
	}

	return &gent.AgentLoopResult{Action: gent.LAContinue}, nil
}

// buildIteration groups assistant text and human feedback. Tool results use nativeToolEntry.
func (r *Agent[T]) buildIteration(response, observation string) *gent.HistoryEntry {
	var messages []*gent.MessageContent

	// Assistant message (response)
	messages = append(messages, &gent.MessageContent{
		Role:  gent.ChatMessageTypeAI,
		Parts: []gent.ContentPart{gent.TextContent{Text: response}},
	})

	// Observation message (Human role) - only if there's an observation
	if observation != "" {
		messages = append(messages, &gent.MessageContent{
			Role:  gent.ChatMessageTypeHuman,
			Parts: []gent.ContentPart{gent.TextContent{Text: observation}},
		})
	}

	return &gent.HistoryEntry{
		Messages: messages,
	}
}

// Apply explicit options before model defaults. A shared loop can serve different bindings.
func (r *Agent[T]) configureRequest(
	execCtx *gent.ExecutionContext, request *gent.ModelCallRequest, params gent.SamplingParams,
) error {
	resolved := &request.Options
	if r.options != nil {
		*resolved = *r.options
	}
	if resolved.Temperature == nil {
		if value, send := params.Temperature.EffectiveValue(); send {
			resolved.Temperature = &value
		}
	}
	if resolved.TopP == nil {
		if value, send := params.TopP.EffectiveValue(); send {
			resolved.TopP = &value
		}
	}
	r.warnRestrictiveSampling(execCtx, *resolved, params)
	return r.output.Configure(request)
}

// warnRestrictiveSampling publishes a warning event when the effective temperature and
// top-p are both set to restrictive values. Vendor guidance (Anthropic, OpenAI) recommends
// adjusting one parameter at a time.
func (r *Agent[T]) warnRestrictiveSampling(
	execCtx *gent.ExecutionContext, resolved gent.CallOptions, params gent.SamplingParams,
) {
	// Both restrictive: temperature < 0.3 (but set) and top-p < 0.8 (but set).
	// Nil pointers mean unset.
	if resolved.Temperature != nil && *resolved.Temperature < 0.3 &&
		resolved.TopP != nil && *resolved.TopP < 0.8 {
		execCtx.PublishCommonEvent(
			"gent:sampling_params_restrictive",
			fmt.Sprintf(
				"temperature (%.2f) and top-p (%.2f) are both restrictive; "+
					"adjust one at a time",
				*resolved.Temperature, *resolved.TopP,
			),
			nil,
		)
	}

	// Only user options can set parameters that the model does not support.
	if params.Temperature.Directive == gent.ParamForbidden &&
		resolved.Temperature != nil {
		execCtx.PublishCommonEvent(
			"gent:sampling_param_forbidden",
			fmt.Sprintf(
				"temperature (%.2f) is forbidden for this model "+
					"and may cause an API error",
				*resolved.Temperature,
			),
			nil,
		)
	}
	if params.TopP.Directive == gent.ParamForbidden &&
		resolved.TopP != nil {
		execCtx.PublishCommonEvent(
			"gent:sampling_param_forbidden",
			fmt.Sprintf(
				"top-p (%.2f) is forbidden for this model "+
					"and may cause an API error",
				*resolved.TopP,
			),
			nil,
		)
	}
}

// callModel streams the response and detects repetition or a response size limit.
func (r *Agent[T]) callModel(
	execCtx *gent.ExecutionContext, streamId, streamTopicId string, messages []*gent.ModelMessage,
) (*gent.ModelCallResponse, *agentutil.RepetitionResult, error) {
	request := gent.NewModelCallRequest(messages)
	configure := func(params gent.SamplingParams) error {
		return r.configureRequest(execCtx, request, params)
	}
	call := gent.ModelCall{StreamId: streamId, StreamTopicId: streamTopicId}
	stream, err := core.GenerateConfiguredStream(
		execCtx, r.modelId, call, request, configure, r.tools(execCtx),
	)
	if err != nil {
		return nil, nil, err
	}

	acc := gent.NewStreamAccumulator()
	detector := agentutil.NewRepetitionDetector(r.repetitionConfig)
	totalChars := 0

	for chunk := range stream.Chunks() {
		acc.Add(chunk)
		text := gent.ContentText(gent.AssistantParts(chunk.Content, gent.AssistantContentIntermediary)) +
			gent.ContentText(gent.AssistantParts(chunk.Content, gent.AssistantContentFinalAnswerCandidate))
		totalChars += len(text)

		// Real-time repetition detection.
		if result := detector.Feed(text); result != nil {
			return finishGuardedStream(execCtx, stream, acc, result)
		}

		// Max response size: truncate and inspect for repetition.
		if r.maxResponseChars > 0 && totalChars > r.maxResponseChars {
			// Two-step check: is the truncated content a loop or just too long?
			if repResult := detector.CheckAccumulated(); repResult != nil {
				return finishGuardedStream(execCtx, stream, acc, repResult)
			}
			return finishGuardedStream(execCtx, stream, acc,
				&agentutil.RepetitionResult{Err: agentutil.ErrMaxResponseSize})
		}
	}

	streamResponse, err := stream.Response()
	if err != nil {
		return nil, nil, err
	}
	// The final response can include content or choice data that is absent from chunks.
	// Use the accumulator only when repetition or size limits stop the stream early.
	// Check final-only content too. Some adapters stream no text when they return tool calls.
	if len(streamResponse.Choices) > 0 && streamResponse.Choices[0] != nil {
		choice := streamResponse.Choices[0]
		// Terminal provider state needs no text guard. nextNative validates the saved choice
		// before it records refusal or reports failure.
		if choice.Completion.Status == gent.ModelStatusRefused ||
			choice.Completion.Status == gent.ModelStatusFailed {
			return streamResponse, nil, nil
		}
		content := gent.ContentText(choice.CandidateContent())
		for _, call := range choice.ToolCalls() {
			if call.FunctionCall != nil {
				content += call.FunctionCall.Arguments
			}
		}
		finalDetector := agentutil.NewRepetitionDetector(r.repetitionConfig)
		if repetition := finalDetector.Feed(content); repetition != nil {
			return streamResponse, repetition, nil
		}
		if r.maxResponseChars > 0 && len(content) > r.maxResponseChars {
			if repetition := finalDetector.CheckAccumulated(); repetition != nil {
				return streamResponse, repetition, nil
			}
			return streamResponse, &agentutil.RepetitionResult{Err: agentutil.ErrMaxResponseSize}, nil
		}
	}
	return streamResponse, nil, nil
}

// Compile-time check that Agent implements gent.Loop.
var _ gent.Loop[string] = (*Agent[string])(nil)
