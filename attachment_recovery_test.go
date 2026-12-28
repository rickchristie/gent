package gent_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type archiveFileStore struct {
	gent.AttachmentStore
	data []byte
	err  error
	src  *bytes.Reader
}

func (s *archiveFileStore) Open(context.Context, *gent.AttachmentRef) (io.ReadCloser, error) {
	if s.err != nil {
		return nil, s.err
	}
	s.src = bytes.NewReader(s.data)
	return io.NopCloser(s.src), nil
}

func TestAttachmentIntegrityAtRead(t *testing.T) {
	ctx := t.Context()
	files := genttest.NewAttachmentStore()
	data := []byte("abcd")
	item := json.RawMessage(fmt.Sprintf(`{"body":"%s"}`, base64.StdEncoding.EncodeToString(data)))
	response := &gent.ProviderContinuation{Provider: "fixture", Items: []json.RawMessage{item}}
	refusal := &gent.ModelRefusal{Code: "unsupported", Content: []gent.ContentPart{gent.PDFPart(data)}}
	model := tt.NewMockModel().AddRawResponse(&gent.ModelCallResponse{Choices: []*gent.ContentChoice{{
		Completion:   gent.ModelCompletion{Status: gent.ModelStatusRefused, Refusal: refusal},
		Continuation: response,
	}}})
	var native *gent.ProviderContinuation
	recorder := prepareRecorder(func(batch *gent.SaveBatch, _ func() (*gent.RunState, error)) error {
		for _, event := range batch.Events {
			if call, ok := event.Payload.(*gent.AfterModelCallEvent); ok {
				native = call.Response.Choices[0].Continuation
			}
		}
		return nil
	})
	runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
		&gent.Config{Runtime: tt.Runtime(model), Recorder: recorder, AttachmentStore: files})
	_, result, err := runner.Run(ctx, "native integrity", gent.NewTask(gent.TextPart("Read.")))
	require.NoError(t, err)
	require.NotNil(t, native)
	ref := result.Refusal.Content[0].(*gent.AttachmentRef)
	type input struct {
		data string
		err  error
	}
	type expected struct {
		message  string
		consumed int
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, tc := range []testCase{
		{"missing", input{err: io.ErrUnexpectedEOF},
			expected{fmt.Sprintf("open attachment %q: unexpected EOF", ref.Id), 0}},
		{"short", input{data: "abc"}, expected{fmt.Sprintf(
			"attachment %q size mismatch: read 3 bytes, expected 4", ref.Id), 3}},
		{"too long", input{data: "abcdefghi"}, expected{fmt.Sprintf(
			"attachment %q size mismatch: read 5 bytes, expected 4", ref.Id), 5}},
		{"different", input{data: "abce"}, expected{fmt.Sprintf(
			"attachment %q SHA-256 mismatch", ref.Id), 4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &archiveFileStore{data: []byte(tc.input.data), err: tc.input.err}
			items, err := native.ReadItems(ctx, store)
			assert.Nil(t, items)
			assert.EqualError(t, err, "gent: read fixture native item 0: gent: "+tc.expected.message)
			if tc.input.err != nil {
				assert.ErrorIs(t, err, tc.input.err)
				return
			}
			require.NotNil(t, store.src)
			assert.Equal(t, tc.expected.consumed, len(store.data)-store.src.Len())
		})
	}
}

// Queue a prepared task, then cut a real archive at the checkpoint just before dispatch.
// The replacement worker must use the original upload even after a failed retrieval.
func TestGlobalAttachmentWorkerRecovery(t *testing.T) {
	ctx := t.Context()
	files, codecs := genttest.NewAttachmentStore(), gent.NewCodecRegistry()
	pdf := genttest.SamplePDF()
	task := gent.NewTask(gent.TextPart("Read the report."), gent.PDFPart(pdf))
	prepared, err := codecs.PrepareTask(ctx, task, files)
	require.NoError(t, err)
	ref := prepared.Messages[0].Parts[1].(*gent.AttachmentRef)
	document, err := codecs.Marshal(prepared)
	require.NoError(t, err)
	var queued gent.Task
	require.NoError(t, codecs.Unmarshal(document, &queued))
	db := new(batchIndex)
	var snapshots []*gent.StoredSnapshot
	recorder := prepareRecorder(func(batch *gent.SaveBatch, capture func() (*gent.RunState, error),
	) error {
		save, err := codecs.PrepareSave(batch, capture, 1)
		if err == nil {
			db.rows = append(db.rows, save.Batch)
			snapshots = append(snapshots, save.Snapshot)
		}
		return err
	})
	loop := react.NewLoop(gent.DefaultModelId, output.NewTextOutput())
	original := tt.NewMockModel().AddResponse("Read.", 1, 1)
	first, execCtx := newTestExecution(t, ctx, loop, &gent.Config{
		Codecs: codecs, Recorder: recorder, AttachmentStore: files, Runtime: tt.Runtime(original)})
	_, _, err = first.NewTurn(execCtx, &queued)
	require.NoError(t, err)
	require.Equal(t, [][]*gent.ModelMessage{task.Messages}, original.CapturedMessages)
	require.Len(t, db.rows, 3)
	head := db.rows[1].Receipt.LastEventSequenceNumber
	require.NotNil(t, snapshots[0])
	require.NotNil(t, snapshots[1])

	type input struct{ snapshot *gent.StoredSnapshot }
	type expected struct {
		answer string
		status gent.ExecutionStatus
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, tc := range []testCase{
		{"batches", input{}, expected{"Done.", gent.ExecutionFinished}},
		{"snapshot with tail", input{snapshots[0]}, expected{"Done.", gent.ExecutionFinished}},
		{"latest snapshot", input{snapshots[1]}, expected{"Done.", gent.ExecutionFinished}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := files.Reads()
			registry, err := gent.NewConfiguredCodecRegistry(react.Codecs())
			require.NoError(t, err)
			state, err := gent.LoadRunState(ctx, registry, db.read, gent.LoadRunOptions{
				RunId: execCtx.RunId(), LastEventNumber: head, Snapshot: tc.input.snapshot, PageSize: 1})
			require.NoError(t, err)
			assert.Equal(t, before, files.Reads())
			missing := errors.New("attachment offline")
			worker := func(model gent.Model, store gent.AttachmentStore) *executor.Runner[string] {
				return executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
					&gent.Config{Runtime: tt.Runtime(model), Codecs: registry, AttachmentStore: store})
			}
			unavailable := &archiveFileStore{AttachmentStore: files, err: missing}
			blocked := tt.NewMockModel()
			answer, result, err := worker(blocked, unavailable).Resume(ctx, state)
			assert.ErrorIs(t, err, missing)
			assert.Empty(t, answer)
			assert.Nil(t, result)
			assert.Zero(t, blocked.CallCount())
			assert.Equal(t, head, state.LastAppliedEventSequenceNumber())
			damaged := &archiveFileStore{AttachmentStore: files, data: make([]byte, len(pdf))}
			answer, result, err = worker(blocked, damaged).Resume(ctx, state)
			require.Error(t, err)
			assert.Empty(t, answer)
			assert.Nil(t, result)
			assert.Zero(t, blocked.CallCount())
			assert.Equal(t, head, state.LastAppliedEventSequenceNumber())

			model := tt.NewMockModel().AddResponse("Done.", 1, 1).AddResponse("Again.", 1, 1)
			runner := worker(model, files)
			restored, err := runner.Restore(ctx, state)
			require.NoError(t, err)
			require.Equal(t, gent.RestoreReady, restored.Status, restored.Detail)
			defer restored.Context.Release()
			saved, err := restored.Context.Task()
			require.NoError(t, err)
			assert.Equal(t, prepared, saved)
			assert.Equal(t, before, files.Reads())
			answer, result, err = runner.Continue(restored.Context)
			require.NoError(t, err)
			assert.Equal(t, tc.expected, expected{answer, result.Status})
			require.Equal(t, [][]*gent.ModelMessage{task.Messages}, model.CapturedMessages)
			follow := gent.NewTask(gent.TextPart("Use it again."), ref)
			answer, _, err = runner.NewTurn(restored.Context, follow)
			require.NoError(t, err)
			assert.Equal(t, "Again.", answer)
			second, err := restored.Context.Task()
			require.NoError(t, err)
			assert.Equal(t, follow, second)
			require.Len(t, model.CapturedMessages, 2)
			last := model.CapturedMessages[1]
			assert.Equal(t, gent.NewTask(gent.TextPart("Use it again."), gent.PDFPart(pdf)).Messages[0],
				last[len(last)-1])
			assert.Equal(t, []gent.AttachmentRef{*ref}, files.Writes())
		})
	}
}
