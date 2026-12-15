package genttest_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/genttest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type testStore struct {
	mu       sync.Mutex
	codecs   *gent.CodecRegistry
	rows     []genttest.Row
	snapshot []byte
}

func (s *testStore) Save(_ context.Context, batch *gent.SaveBatch,
	capture func() (*gent.RunState, error),
) error {
	data, err := s.codecs.Marshal(batch)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, row := range s.rows {
		if row.Receipt.BatchId == batch.BatchId {
			if !bytes.Equal(row.Document, data) {
				return fmt.Errorf("conflicting bytes for %s", batch.BatchId)
			}
			return nil
		}
	}
	if len(s.rows) == 0 {
		state, err := capture()
		if err != nil {
			return err
		}
		s.snapshot, err = s.codecs.MarshalRunState(state)
		if err != nil {
			return err
		}
	}
	s.rows = append(s.rows, genttest.Row{Document: data, Receipt: batch.Receipt()})
	return nil
}

func TestHarnessOutputInstructions(t *testing.T) {
	h := genttest.NewHarness(t, genttest.Script{genttest.Stop{}, genttest.Answer{Text: "OK"}})
	runner := h.Runner(&gent.Config{IncludeOutputInstructions: true})
	execCtx, err := runner.NewExecutionContext(t.Context(), "policy")
	require.NoError(t, err)
	defer execCtx.Release()
	task := gent.NewTask(gent.TextPart("Check."))
	task.Instructions = []*gent.ModelMessage{gent.TextParts(gent.ChatMessageTypeSystem, "Policy.")}
	_, paused, err := runner.NewTurn(execCtx, task)
	require.NoError(t, err)
	require.Equal(t, gent.ExecutionPaused, paused.Status)
	want := []*gent.ModelMessage{
		gent.TextParts(gent.ChatMessageTypeSystem, "Policy."),
		gent.TextParts(gent.ChatMessageTypeSystem, "Return the answer as text."),
	}
	assert.Equal(t, want, execCtx.Instructions())
	value, result, err := runner.Continue(execCtx)
	require.NoError(t, err)
	assert.Equal(t, "OK", value)
	assert.Equal(t, gent.ExecutionFinished, result.Status)
	assert.Equal(t, want, execCtx.Instructions())
	assert.Equal(t, []genttest.Call{
		{Operation: genttest.NewTurnCall, RunId: execCtx.RunId(), Task: task, Instructions: want},
		{Operation: genttest.ContinueCall, RunId: execCtx.RunId()},
	}, h.Calls())
}

func TestWorkerSaveFailures(t *testing.T) {
	type input struct{ point genttest.Point }
	type expected struct {
		rows        int
		persistence bool
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	cases := []testCase{
		{"before admission", input{genttest.BeforeNewTurn(1)}, expected{}},
		{"rejected admission", input{genttest.BeforeSave(1)}, expected{0, true}},
		{"lost acknowledgement", input{genttest.AfterCommit(2)}, expected{2, true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			store := &testStore{codecs: gent.NewCodecRegistry()}
			cfg := &gent.Config{Codecs: store.codecs, Recorder: store}
			h := genttest.NewHarness(t, nil)
			sentinel := errors.New("connection lost")
			h.At(tc.in.point).FailOnce(sentinel)
			runner := h.Runner(cfg)
			execCtx, err := runner.NewExecutionContext(ctx, "first worker")
			require.NoError(t, err)
			defer execCtx.Release()
			task := gent.NewTask(gent.TextPart("Check."))
			task.Instructions = []*gent.ModelMessage{gent.TextParts(gent.ChatMessageTypeSystem, "Policy.")}
			value, result, err := runner.NewTurn(execCtx, task)
			assert.ErrorIs(t, err, sentinel)
			assert.Equal(t, "", value)
			assert.Nil(t, result)
			var uncertain *gent.PersistenceError
			assert.Equal(t, tc.want.persistence, errors.As(err, &uncertain))
			require.Len(t, store.rows, tc.want.rows)
			assert.Equal(t, []genttest.Call{{Operation: genttest.NewTurnCall, RunId: execCtx.RunId(),
				Task: task, Instructions: task.Instructions}}, h.Calls())
			execCtx.Release()

			newHarness := genttest.NewHarness(t, nil)
			replacement := newHarness.Runner(cfg)
			if tc.want.rows == 0 {
				fresh, err := replacement.NewExecutionContext(ctx, "unbound retry")
				require.NoError(t, err)
				defer fresh.Release()
				value, result, err = replacement.NewTurn(fresh, task)
				require.NoError(t, err)
			} else {
				// Reconcile the exact request. A repeated write cannot create a second row.
				require.Equal(t, store.rows[1].Receipt, uncertain.Batch.Receipt())
				require.NoError(t, store.Save(ctx, uncertain.Batch, nil))
				require.Len(t, store.rows, 2)
				load, err := store.codecs.UnmarshalRunState(store.snapshot)
				require.NoError(t, err)
				require.Equal(t, gent.RunStateReady, load.Status)
				tail := store.rows[1]
				applied, err := load.State.ApplyStoredBatch(tail.Document, &tail.Receipt, store.codecs)
				require.NoError(t, err)
				require.Equal(t, &gent.ApplyStateResult{Status: gent.ApplyApplied}, applied)
				restored, err := replacement.Restore(ctx, load.State)
				require.NoError(t, err)
				require.Equal(t, gent.RestoreReady, restored.Status)
				defer restored.Context.Release()
				var continuedErr error
				value, result, continuedErr = replacement.Continue(restored.Context)
				require.NoError(t, continuedErr)
				assert.Equal(t, []genttest.Call{
					{Operation: genttest.RestoreCall, RunId: execCtx.RunId(), Task: task,
						Cursor: tail.Receipt.LastEventSequenceNumber, Instructions: task.Instructions},
					{Operation: genttest.ContinueCall, RunId: execCtx.RunId()},
				}, newHarness.Calls())
			}
			require.NotNil(t, result)
			assert.Equal(t, gent.ExecutionFinished, result.Status)
			assert.Equal(t, "OK", value)
		})
	}
}

func TestHarnessWorkerBeforeAdmission(t *testing.T) {
	ctx := t.Context()
	h := genttest.NewHarness(t, nil)
	store := &testStore{codecs: gent.NewCodecRegistry()}
	worker := h.Runner(&gent.Config{Recorder: store, Codecs: store.codecs})
	task := gent.NewTask(gent.TextPart("Check."))
	task.Instructions = []*gent.ModelMessage{gent.TextParts(gent.ChatMessageTypeSystem, "Policy.")}
	failure := errors.New("worker stopped before admission")
	h.At(genttest.BeforeNewTurn(1)).FailOnce(failure)
	value, result, err := worker.Run(ctx, "job", task)
	assert.ErrorIs(t, err, failure)
	assert.Empty(t, store.rows)
	assert.Equal(t, "", value)
	assert.Nil(t, result)
	first := h.Calls()
	require.Len(t, first, 1)

	// The name can be the same on retry. No turn was accepted, so start a new run.
	value, result, err = worker.Run(ctx, "job", task)
	require.NoError(t, err)
	assert.Equal(t, "OK", value)
	assert.Equal(t, gent.ExecutionFinished, result.Status)
	var batch gent.SaveBatch
	require.NoError(t, store.codecs.Unmarshal(store.rows[0].Document, &batch))
	assert.NotEqual(t, first[0].RunId, batch.RunId)
	assert.Equal(t, []genttest.Call{
		{Operation: genttest.NewTurnCall, RunId: first[0].RunId, Task: task,
			Instructions: task.Instructions},
		{Operation: genttest.NewTurnCall, RunId: batch.RunId, Task: task,
			Instructions: task.Instructions},
	}, h.Calls())
}

func TestHarnessWorkerRejectedRestore(t *testing.T) {
	h := genttest.NewHarness(t, nil)
	worker := h.Runner(&gent.Config{})
	value, result, err := worker.Resume(t.Context(), gent.NewRunState("empty"))
	assert.ErrorIs(t, err, gent.ErrInvalidArchive)
	assert.Equal(t, "", value)
	assert.Nil(t, result)
	assert.Equal(t, []genttest.Call{{Operation: genttest.RestoreCall, RunId: "empty"}}, h.Calls())
}

func TestGateAllowsConcurrentReadsAndStop(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	h := genttest.NewHarness(t, genttest.Script{genttest.Answer{Text: "Finished."}})
	store := &testStore{codecs: gent.NewCodecRegistry()}
	cfg := &gent.Config{Recorder: store, Codecs: store.codecs}
	runner := h.Runner(cfg)
	execCtx, err := runner.NewExecutionContext(ctx, "worker")
	require.NoError(t, err)
	defer execCtx.Release()
	task := gent.NewTask(gent.TextPart("Start."))
	gate := h.At(genttest.BeforeModelCall(1).ForRun(execCtx.RunId())).Hold()
	type outcome struct {
		value  string
		result *gent.ExecutionResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		value, result, err := runner.NewTurn(execCtx, task)
		done <- outcome{value, result, err}
	}()
	require.NoError(t, gate.Wait(ctx))
	value, result, err := runner.Continue(execCtx)
	require.NoError(t, err)
	assert.Equal(t, "", value)
	assert.Equal(t, &gent.ExecutionResult{Status: gent.ExecutionBusy}, result)
	view := gent.NewRunView(execCtx.RunId())
	store.mu.Lock()
	rows := append([]genttest.Row(nil), store.rows...)
	store.mu.Unlock()
	require.NotEmpty(t, rows)
	for _, row := range rows {
		applied, err := view.ApplyStoredBatch(row.Document, &row.Receipt, store.codecs)
		require.NoError(t, err)
		require.Equal(t, gent.ApplyApplied, applied.Status)
	}
	execCtx.Stop()
	gate.Release()
	select {
	case out := <-done:
		require.NoError(t, out.err)
		require.NotNil(t, out.result)
		assert.Equal(t, gent.ExecutionPaused, out.result.Status)
		assert.Equal(t, gent.TerminationStopped, out.result.TerminationReason)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	value, result, err = runner.Continue(execCtx)
	require.NoError(t, err)
	assert.Equal(t, "Finished.", value)
	assert.Equal(t, gent.ExecutionFinished, result.Status)
	value, result, err = runner.Continue(execCtx)
	require.NoError(t, err)
	assert.Equal(t, "", value)
	assert.Equal(t, &gent.ExecutionResult{Status: gent.ExecutionNoActiveTurn}, result)
}

func TestManagedToolsAndScriptPositionSurviveReplacement(t *testing.T) {
	failure := errors.New("lookup unavailable")
	steps := genttest.Script{
		genttest.HistoryMessage{Role: gent.ChatMessageTypeAI,
			Parts: []gent.ContentPart{gent.TextPart("Checking policy.")}},
		genttest.ToolCall{Name: "lookup", Err: failure},
		genttest.ToolCall{Name: "lookup", Result: []gent.ContentPart{gent.TextPart("allowed")}},
		genttest.Stop{},
		genttest.Answer{Text: "Approved."},
	}
	run := genttest.Record(t, genttest.Scenario{Steps: steps})
	require.NoError(t, run.Err)
	require.Equal(t, gent.ExecutionPaused, run.Result.Status)
	view := run.RunView(t)
	var toolErrors []string
	for _, event := range view.Activity {
		if call, ok := event.Payload.(*gent.AfterToolCallEvent); ok {
			assert.Equal(t, "lookup", call.ToolName)
			message := ""
			if call.Error != nil {
				message = call.Error.Error()
			}
			toolErrors = append(toolErrors, message)
		}
	}
	assert.Equal(t, []string{"lookup unavailable", ""}, toolErrors)
	for _, row := range run.Rows() {
		t.Run(fmt.Sprint(row.Receipt.LastEventSequenceNumber), func(t *testing.T) {
			// A different harness has no memory of the old script index or tool execution.
			runner := genttest.NewHarness(t, steps).Runner(&gent.Config{AttachmentStore: run.Files})
			prefix := run.Through(t, row.Receipt.LastEventSequenceNumber)
			restored, err := runner.Restore(t.Context(), prefix.RunState(t))
			require.NoError(t, err)
			require.Equal(t, gent.RestoreReady, restored.Status)
			defer restored.Context.Release()
			value, result, err := runner.Continue(restored.Context)
			require.NoError(t, err)
			if result.Status == gent.ExecutionPaused {
				value, result, err = runner.Continue(restored.Context)
				require.NoError(t, err)
			}
			assert.Equal(t, "Approved.", value)
			assert.Equal(t, gent.ExecutionFinished, result.Status)
		})
	}
}

func TestReplaceUnfinishedTurn(t *testing.T) {
	original := gent.NewTask(gent.TextPart("Old task."))
	policy := []*gent.ModelMessage{gent.TextParts(gent.ChatMessageTypeSystem, "Original policy.")}
	original.Instructions = policy
	run := genttest.Record(t, genttest.Scenario{Task: original, Steps: genttest.Script{
		genttest.Stop{}, genttest.Answer{Text: "Unused."},
	}})
	require.NoError(t, run.Err)
	require.Equal(t, gent.ExecutionPaused, run.Result.Status)
	type input struct{ instructions []*gent.ModelMessage }
	type expected struct{ effective []*gent.ModelMessage }
	type testCase struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []testCase{
		{"inherit", input{}, expected{policy}},
		{"clear", input{[]*gent.ModelMessage{}}, expected{[]*gent.ModelMessage{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := genttest.NewHarness(t, genttest.Script{genttest.Answer{Text: "Replacement."}})
			codecs := gent.NewCodecRegistry()
			store := &testStore{codecs: codecs}
			runner := h.Runner(&gent.Config{Recorder: store, Codecs: codecs})
			restored, err := runner.Restore(t.Context(), run.RunState(t))
			require.NoError(t, err)
			require.Equal(t, gent.RestoreReady, restored.Status)
			defer restored.Context.Release()
			task := gent.NewTask(gent.TextPart("New task."))
			task.Instructions = tc.in.instructions
			value, result, err := runner.NewTurn(restored.Context, task)
			require.NoError(t, err)
			assert.Equal(t, "Replacement.", value)
			assert.Equal(t, gent.ExecutionFinished, result.Status)
			assert.Equal(t, []genttest.Call{
				{Operation: genttest.RestoreCall, RunId: run.RunId, Cursor: run.Cursor(),
					Task: original, Instructions: policy},
				{Operation: genttest.NewTurnCall, RunId: run.RunId, Task: task,
					Instructions: tc.want.effective},
			}, h.Calls())
			view := run.RunView(t)
			for _, row := range store.rows {
				applied, err := view.ApplyStoredBatch(row.Document, &row.Receipt, codecs)
				require.NoError(t, err)
				require.Equal(t, gent.ApplyApplied, applied.Status)
			}
			var reasons []gent.TerminationReason
			for _, event := range view.Activity {
				if end, ok := event.Payload.(*gent.AfterExecutionEvent); ok {
					reasons = append(reasons, end.TerminationReason)
				}
			}
			assert.Equal(t, []gent.TerminationReason{
				gent.TerminationCanceled, gent.TerminationSuccess,
			}, reasons)
		})
	}
}

func TestApplicationLoopUsesHarnessServices(t *testing.T) {
	h := genttest.NewHarness(t, genttest.Script{genttest.Answer{Text: "Reviewed."}})
	store := &testStore{codecs: gent.NewCodecRegistry()}
	loop := react.NewAgent(h.Model(0))
	cfg := &gent.Config{Recorder: h.WrapRecorder(store), Codecs: store.codecs}
	worker := executor.NewRunner(loop, cfg)
	execCtx, err := worker.NewExecutionContext(t.Context(), "application loop")
	require.NoError(t, err)
	defer execCtx.Release()
	failure := errors.New("storage unavailable")
	h.At(genttest.BeforeSave(1)).FailOnce(failure)
	task := gent.NewTask(gent.TextPart("Review this."))
	value, result, err := worker.NewTurn(execCtx, task)
	require.ErrorIs(t, err, failure)
	assert.Equal(t, "", value)
	assert.Nil(t, result)
	require.Empty(t, store.rows)
	fresh, err := worker.NewExecutionContext(t.Context(), "retry unbound run")
	require.NoError(t, err)
	defer fresh.Release()
	value, result, err = worker.NewTurn(fresh, task)
	require.NoError(t, err)
	assert.Equal(t, "Reviewed.", value)
	assert.Equal(t, gent.ExecutionFinished, result.Status)
	require.NotEmpty(t, store.rows)
}
