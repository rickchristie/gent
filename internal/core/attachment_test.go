package gent

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/rickchristie/gent/internal/fixturefiles"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testFiles() *fixturefiles.Store[AttachmentRef] {
	return fixturefiles.New(func(r *AttachmentRef) string { return r.Id })
}

func expectedFile(id, mime string, data []byte) *AttachmentRef {
	return &AttachmentRef{Id: id, SHA256: fileDigest(data), MIMEType: mime, SizeBytes: len(data)}
}

// Exercise the same admission, model, Recorder, and restore paths an application uses.
// Plain tables make a duplicate body visible even when a compression policy could hide it.
func TestRunStoresOneTextAndOnlyFileReferences(t *testing.T) {
	ctx := context.Background()
	files := testFiles()
	codecs := NewCodecRegistry(WithCodecCompression(CodecCompressionNone))
	recorder := &runStateRecorder{codecs: codecs, capture: true}
	prompt := strings.Repeat("Review the attached records. ", 4096)
	input := []ContentPart{TextPart(prompt)}
	for i, mime := range []string{"image/png", "image/jpeg", "image/webp", "application/pdf"} {
		input = append(input, BinaryContent{MIMEType: mime,
			Data: bytes.Repeat([]byte{85, byte(i + 1), 191}, 257)})
	}
	task := NewTask(input...)
	header := TextPart("Describe the records.")
	task.Instructions = []*ModelMessage{{Role: ChatMessageTypeSystem, Parts: []ContentPart{
		header, input[4],
	}}}
	model := &requestOwnershipModel{}
	var saved []ContentPart
	var prefix []*ModelMessage
	var reads []string
	config := &Config{Runtime: modelRuntime(model),
		Recorder: recorder, Codecs: codecs, AttachmentStore: files}
	deliveries := make(chan []ContentPart, 4)
	for _, mode := range []SubscriberDelivery{SubscriberLive, SubscriberAccepted} {
		observer := &subscriberCallbacks{event: func(_ context.Context, event *RecordedEvent) error {
			var req *ModelCallRequest
			switch call := event.Payload.(type) {
			case *BeforeModelCallEvent:
				req = call.Request
			case *AfterModelCallEvent:
				req = call.Request
			default:
				return nil
			}
			parts, err := cloneOwned(codecs, req.Messages[0].Parts)
			if err == nil {
				deliveries <- parts
			}
			return err
		}, stop: func(context.Context, *SubscriberStop) {}}
		config.Subscribers = append(config.Subscribers, &SubscriberRegistration{
			Delivery: mode, Subscriber: observer,
		})
	}
	config.Hooks = requestOwnershipHooks(func(req *ModelCallRequest) {
		assert.Equal(t, saved, req.Messages[0].Parts)
		assert.Empty(t, files.Reads())
		req.Messages[0].Parts = append(req.Messages[0].Parts, TextPart("Use the file order."))
	})
	loop := &turnTestLoop{next: func(execCtx *ExecutionContext) (*AgentLoopResult, error) {
		writes := files.Writes()
		require.Len(t, writes, 5)
		saved = append(saved, input[0])
		for i, part := range input[1:] {
			file := part.(BinaryContent)
			ref := expectedFile(writes[i+1].Id, file.MIMEType, file.Data)
			saved = append(saved, ref)
			reads = append(reads, ref.Id)
		}
		pdf := input[4].(BinaryContent)
		headerFile := expectedFile(writes[0].Id, pdf.MIMEType, pdf.Data)
		assert.NotEqual(t, headerFile.Id, writes[4].Id)
		prefix = []*ModelMessage{{Role: ChatMessageTypeSystem, Parts: []ContentPart{header, headerFile}}}
		owned, err := execCtx.Task()
		if err != nil {
			return nil, err
		}
		assert.Equal(t, saved, owned.Messages[0].Parts)
		assert.Equal(t, saved, execCtx.History().Entries[0].Messages[0].Parts)
		assert.Equal(t, prefix, execCtx.Instructions())
		assert.Equal(t, prefix, owned.Instructions)
		assert.Empty(t, files.Reads())
		stream, err := execCtx.GenerateModelStream(DefaultModelId, ModelCall{},
			NewModelCallRequest(owned.Messages))
		if err != nil {
			return nil, err
		}
		defer stream.Close()
		if _, err := stream.Response(); err != nil {
			return nil, err
		}
		return acceptTurnText(execCtx, "Reviewed.")
	}}
	runner := NewRunner[string](loop, config)
	execCtx, err := runner.NewExecutionContext(ctx, "file inspection")
	require.NoError(t, err)
	defer execCtx.Release()
	run := execCtx.RunId()
	answer, result, err := runner.NewTurn(execCtx, task)
	require.NoError(t, err)
	assert.Equal(t, "Reviewed.", answer)
	assert.Equal(t, []ContentPart{TextPart("Reviewed.")}, result.Output)
	assert.Equal(t, append(slices.Clone(input), TextPart("Use the file order.")),
		model.request.Messages[0].Parts)
	assert.Equal(t, reads, files.Reads())
	require.Len(t, deliveries, 4)
	for range 4 {
		assert.Equal(t, append(slices.Clone(saved), TextPart("Use the file order.")), <-deliveries)
	}
	state, view := NewRunState(run), NewRunView(run)
	check := func(data []byte, copies int) {
		t.Helper()
		assert.Equal(t, copies, bytes.Count(data, []byte(prompt)), "original prompt body count")
		for _, part := range input[1:] {
			file := part.(BinaryContent)
			encoded := base64.StdEncoding.EncodeToString(file.Data)
			assert.Equal(t, 0, bytes.Count(data, []byte(encoded)), "embedded "+file.MIMEType)
		}
	}
	require.Len(t, recorder.batches, 3)
	for index, data := range recorder.batches {
		copies := 0
		if index == 0 {
			copies = 1
		}
		check(data, copies)
		applyRecordedState(t, state, codecs, data)
		var batch SaveBatch
		require.NoError(t, codecs.Unmarshal(data, &batch))
		applied, err := view.Apply(&batch, codecs)
		require.NoError(t, err)
		require.Equal(t, &ApplyStateResult{Status: ApplyApplied}, applied)
		snapshot := encodeRunState(t, codecs, recorder.states[index])
		check(snapshot, 1)
		load, err := codecs.UnmarshalRunState(snapshot)
		require.NoError(t, err)
		require.Equal(t, RunStateReady, load.Status)
		for _, tail := range recorder.batches[index+1:] {
			applyRecordedState(t, load.State, codecs, tail)
		}
		handle, err := runner.Restore(ctx, load.State)
		require.NoError(t, err)
		require.Equal(t, RestoreReady, handle.Status)
		original, err := handle.Context.Task()
		require.NoError(t, err)
		assert.Equal(t, saved, original.Messages[0].Parts)
		handle.Context.Release()
	}
	archive, err := codecs.Marshal(view)
	require.NoError(t, err)
	check(archive, 1)
	var restored RunView
	require.NoError(t, codecs.Unmarshal(archive, &restored))
	assert.Equal(t, saved, restored.History.Entries[0].Messages[0].Parts)
	assert.Equal(t, reads, files.Reads())
	selected := saved[3].(*AttachmentRef)
	reader, err := files.Open(ctx, selected)
	require.NoError(t, err)
	data, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.NoError(t, reader.Close())
	assert.Equal(t, input[3].(BinaryContent).Data, data)
	assert.Equal(t, append(reads, selected.Id), files.Reads())
}

type interruptFileSave struct {
	*runStateRecorder
	fail bool
	err  error
}

func (s *interruptFileSave) Save(ctx context.Context, batch *SaveBatch,
	capture func() (*RunState, error),
) error {
	if s.fail {
		return s.err
	}
	return s.runStateRecorder.Save(ctx, batch, capture)
}

type faultFileStore struct {
	AttachmentStore
	err     error
	corrupt bool
}

func (s faultFileStore) Put(ctx context.Context, r *AttachmentRef, src io.Reader) error {
	if s.err != nil {
		return s.err
	}
	return s.AttachmentStore.Put(ctx, r, src)
}

func (s faultFileStore) Open(ctx context.Context, r *AttachmentRef) (io.ReadCloser, error) {
	if s.corrupt {
		return io.NopCloser(strings.NewReader(strings.Repeat("!", r.SizeBytes))), nil
	}
	return s.AttachmentStore.Open(ctx, r)
}

func TestFileFailuresPreserveAcceptedTurn(t *testing.T) {
	type input struct{ fault string }
	type expected struct{ reads, acceptedBatches int }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, test := range []testCase{
		{"missing configuration", input{"no store"}, expected{}},
		{"failed file write", input{"put"}, expected{}},
		{"interruption after file write", input{"save"}, expected{}},
		{"corrupt read at dispatch", input{"open"}, expected{0, 2}},
		{"hook returns a nil message", input{"nil message"}, expected{0, 2}},
		{"hook returns a nil file", input{"nil file"}, expected{0, 2}},
		{"loop supplies an unknown reference", input{"loop reference"}, expected{1, 2}},
		{"hook supplies an unknown reference", input{"hook reference"}, expected{1, 2}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			files := testFiles()
			codecs := NewCodecRegistry()
			cause := errors.New("storage fixture interrupted")
			recorder := &interruptFileSave{runStateRecorder: &runStateRecorder{
				codecs: codecs, capture: true}, err: cause}
			model := &requestOwnershipModel{}
			config := &Config{Runtime: modelRuntime(model),
				Codecs: codecs, Recorder: recorder, AttachmentStore: files}
			var extra *AttachmentRef
			loop := &turnTestLoop{next: func(e *ExecutionContext) (*AgentLoopResult, error) {
				task, err := e.Task()
				if err != nil {
					return nil, err
				}
				if extra != nil {
					task.Messages[0].Parts = append(task.Messages[0].Parts, extra)
				}
				stream, err := e.GenerateModelStream(
					DefaultModelId, ModelCall{}, NewModelCallRequest(task.Messages))
				if err != nil {
					return nil, err
				}
				defer stream.Close()
				if _, err = stream.Response(); err != nil {
					return nil, err
				}
				return acceptTurnText(e, "Accepted.")
			}}
			runner := NewRunner[string](loop, config)
			handle, err := runner.NewExecutionContext(ctx, test.name)
			require.NoError(t, err)
			defer handle.Release()
			_, _, err = runner.NewTurn(handle, NewTask(TextPart("Previous.")))
			require.NoError(t, err)
			prior := len(recorder.batches)
			old := slices.Clone(recorder.batches)
			priorRequest := model.request
			var outside string
			switch test.input.fault {
			case "no store":
				config.AttachmentStore = nil
			case "put":
				config.AttachmentStore = faultFileStore{AttachmentStore: files, err: cause}
			case "save":
				recorder.fail = true
			case "open":
				config.AttachmentStore = faultFileStore{AttachmentStore: files, corrupt: true}
			case "nil message":
				config.Hooks = requestOwnershipHooks(func(req *ModelCallRequest) { req.Messages[0] = nil })
				outside = "item 0: gent: model message is nil"
			case "nil file":
				config.Hooks = requestOwnershipHooks(func(req *ModelCallRequest) {
					req.Messages[0].Parts[0] = (*BinaryContent)(nil)
				})
				outside = "item 0: item 0: gent: content part is nil"
			case "loop reference", "hook reference":
				ref := expectedFile("01026cf2-f61a-4dcc-8c88-c298e68d5266", "image/png", []byte("missing"))
				outside = fmt.Sprintf("item 0: item 1: gent: open attachment %q: missing file %q",
					ref.Id, ref.Id)
				if test.input.fault == "loop reference" {
					extra = ref
				} else {
					config.Hooks = requestOwnershipHooks(func(req *ModelCallRequest) {
						req.Messages[0].Parts = append(req.Messages[0].Parts, ref)
					})
				}
			}
			previous := encodeRunState(t, codecs, recorder.states[prior-1])
			load, err := codecs.UnmarshalRunState(previous)
			require.NoError(t, err)
			attempt, err := runner.Restore(ctx, load.State)
			require.NoError(t, err)
			require.Equal(t, RestoreReady, attempt.Status)
			defer attempt.Context.Release()
			value, result, err := runner.NewTurn(attempt.Context, NewTask(PDFPart([]byte("document"))))
			require.Error(t, err)
			if outside != "" {
				assert.EqualError(t, err, fmt.Sprintf("gent: Loop.Next %T failed in run %q "+
					"turn %q iteration 2: %s", loop, handle.RunId(), attempt.Context.TurnId(), outside))
				assert.Same(t, priorRequest, model.request)
			}
			if test.input.fault == "put" || test.input.fault == "save" {
				assert.ErrorIs(t, err, cause)
			}
			assert.Equal(t, "", value)
			assert.Nil(t, result)
			assert.Equal(t, old, recorder.batches[:prior])
			assert.Equal(t, test.expected.acceptedBatches, len(recorder.batches)-prior)
			// A failed Save can leave an uploaded file. Only an accepted admission counts,
			// even if later execution failed before the model received the file.
			view := NewRunView(handle.RunId())
			for _, data := range recorder.batches {
				applied, err := view.ApplyStoredBatch(data, nil, codecs)
				require.NoError(t, err)
				require.Equal(t, &ApplyStateResult{Status: ApplyApplied}, applied)
			}
			if writes := files.Writes(); len(writes) > 0 {
				assert.Equal(t, test.expected.acceptedBatches > 0, view.HasAttachment(writes[0].Id))
			} else {
				assert.Empty(t, slices.Collect(RunAttachments(view)))
			}
			assert.Len(t, files.Reads(), test.expected.reads)
			config.AttachmentStore, recorder.fail, config.Hooks, extra = files, false, nil, nil
			recovered := NewRunState(handle.RunId())
			for _, data := range recorder.batches {
				applyRecordedState(t, recovered, codecs, data)
			}
			fresh, err := runner.Restore(ctx, recovered)
			require.NoError(t, err)
			require.Equal(t, RestoreReady, fresh.Status)
			defer fresh.Context.Release()
			if test.expected.acceptedBatches != 0 {
				value, result, err = runner.Continue(fresh.Context)
			} else {
				task, err := fresh.Context.Task()
				require.NoError(t, err)
				assert.Equal(t, NewTask(TextPart("Previous.")), task)
				value, result, err = runner.NewTurn(fresh.Context, NewTask(PDFPart([]byte("document"))))
			}
			require.NoError(t, err)
			assert.Equal(t, "Accepted.", value)
			assert.Equal(t, ExecutionFinished, result.Status)
		})
	}
}
