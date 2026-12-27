package genttest_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/output"
	"github.com/rickchristie/gent/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type policyDecision struct {
	Id int `json:"id"`
}

func TestTypedWorkerPauseAndRefusal(t *testing.T) {
	processor, err := output.NewJsonOutput[policyDecision]()
	require.NoError(t, err)
	h := genttest.NewHarness(t, genttest.Script{
		genttest.Refusal{Code: "policy", Text: "Declined."},
	})
	var execCtx *gent.ExecutionContext
	loop := react.NewLoop(gent.DefaultModelId, processor)
	worker := executor.NewRunner(loop,
		&gent.Config{Runtime: h.Runtime(), Hooks: stopFirstCall(&execCtx)})
	execCtx, err = worker.NewExecutionContext(t.Context(), "review")
	require.NoError(t, err)
	defer execCtx.Release()
	task := gent.NewTask(gent.TextPart("Review this."))
	value, pause, err := worker.NewTurn(execCtx, task)
	require.NoError(t, err)
	assert.Equal(t, policyDecision{}, value)
	assert.Equal(t, &gent.ExecutionResult{Status: gent.ExecutionPaused, TurnId: execCtx.TurnId(),
		TerminationReason: gent.TerminationStopped}, pause)
	value, result, err := worker.Continue(execCtx)
	require.NoError(t, err)
	assert.Equal(t, policyDecision{}, value)
	assert.Equal(t, &gent.ExecutionResult{
		Status: gent.ExecutionFinished, TurnId: pause.TurnId, TerminationReason: gent.TerminationRefused,
		Refusal: &gent.ModelRefusal{
			Code: "policy", Content: []gent.ContentPart{gent.TextPart("Declined.")},
		},
	}, result)
	assert.Equal(t, []genttest.Call{
		{Operation: genttest.NewTurnCall, RunId: execCtx.RunId(), Task: task},
		{Operation: genttest.ContinueCall, RunId: execCtx.RunId()},
	}, h.Calls())
}

func TestTypedWorkerSaveControls(t *testing.T) {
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
	for _, tc := range []testCase{
		{"before admission", input{genttest.BeforeNewTurn(1)}, expected{}},
		{"before save", input{genttest.BeforeSave(1)}, expected{0, true}},
		{"lost acknowledgement", input{genttest.AfterCommit(2)}, expected{2, true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			task := gent.NewTask(gent.TextPart("Check."))
			script := genttest.Script{genttest.Answer{Text: `{"id":9007199254740993}`}}
			processor, err := output.NewJsonOutput[*policyDecision]()
			require.NoError(t, err)
			store := &testStore{codecs: gent.NewCodecRegistry()}
			cfg := &gent.Config{Codecs: store.codecs, Recorder: store}
			h := genttest.NewHarness(t, script)
			failure := errors.New("connection lost")
			h.At(tc.in.point).FailOnce(failure)
			cfg.Runtime = h.Runtime()
			loop := react.NewLoop(gent.DefaultModelId, processor)
			var worker *executor.Runner[*policyDecision] = executor.NewRunner(loop, cfg)
			value, result, err := worker.Run(ctx, "check", task)
			assert.ErrorIs(t, err, failure)
			var uncertain *gent.PersistenceError
			assert.Equal(t, tc.want.persistence, errors.As(err, &uncertain))
			assert.Nil(t, result)
			assert.Nil(t, value)
			require.Len(t, store.rows, tc.want.rows)
			calls := h.Calls()
			require.Len(t, calls, 1)
			id := calls[0].RunId
			assert.Equal(t, []genttest.Call{
				{Operation: genttest.NewTurnCall, RunId: id, Task: task},
			}, calls)

			next := genttest.NewHarness(t, script)
			replacement := *cfg
			replacement.Runtime = next.Runtime()
			worker = executor.NewRunner(loop, &replacement)
			if tc.want.rows == 0 {
				value, result, err = worker.Run(ctx, "retry", task)
				require.NoError(t, err)
				assert.NotEqual(t, id, store.rows[0].Batch(t, store.codecs).RunId)
			} else {
				require.Equal(t, store.rows[1].Receipt, uncertain.Batch.Receipt())
				require.NoError(t, store.Save(ctx, uncertain.Batch, nil))
				require.Len(t, store.rows, tc.want.rows)
				state := loadWorkerState(t, store)
				cursor := state.LastAppliedEventSequenceNumber()
				value, result, err = worker.Resume(ctx, state)
				require.NoError(t, err)
				assert.Equal(t, []genttest.Call{
					{Operation: genttest.RestoreCall, RunId: id, Cursor: cursor, Task: task},
					{Operation: genttest.ContinueCall, RunId: id},
				}, next.Calls())
			}
			assert.Equal(t, &policyDecision{Id: 9007199254740993}, value)
			first := store.rows[0].Batch(t, store.codecs)
			assert.Equal(t, &gent.ExecutionResult{
				Status: gent.ExecutionFinished, TurnId: first.Events[0].TurnId,
				TerminationReason: gent.TerminationSuccess,
				Output:            []gent.ContentPart{gent.TextPart(`{"id":9007199254740993}`)},
			}, result)
			state := loadWorkerState(t, store)
			got, err := gent.SavedOutputValue[*policyDecision](store.codecs, state.CurrentTurnOutcome())
			require.NoError(t, err)
			assert.Equal(t, value, got)
		})
	}
}

// Start at the first RunStateSnapshot and read only the accepted rows after it.
func loadWorkerState(t *testing.T, store *testStore) *gent.RunState {
	t.Helper()
	first := store.rows[0].Batch(t, store.codecs)
	last := store.rows[len(store.rows)-1].Receipt.LastEventSequenceNumber
	read := func(_ context.Context, start, end, limit int) ([]gent.StoredBatch, error) {
		var page []gent.StoredBatch
		for _, row := range store.rows {
			n := row.Receipt.FirstEventSequenceNumber
			if n >= start && n <= end && len(page) < limit {
				page = append(page, row)
			}
		}
		return page, nil
	}
	state, err := gent.LoadRunState(t.Context(), store.codecs, read, gent.LoadRunOptions{
		RunId: first.RunId, LastEventNumber: last, PageSize: 2,
		Snapshot: &gent.StoredSnapshot{Document: store.snapshot,
			EventNumber: first.Receipt().LastEventSequenceNumber},
	})
	require.NoError(t, err)
	return state
}

func TestTypedWorkerResumesCorrection(t *testing.T) {
	// A worker uses the caller's schema but does not know its Go type.
	inferred, err := output.NewJsonOutput[policyDecision]()
	require.NoError(t, err)
	document, err := inferred.MarshalSchema()
	require.NoError(t, err)
	processor, err := output.NewSchemaOutputFromJSON[json.RawMessage](document)
	require.NoError(t, err)
	const wrong = `{"id":9007199254740992}`
	const right = `{"id":9007199254740993}`
	const retry = "Use the ID returned by lookup."
	var candidates []string
	processor.SetCustomValidator("match", func(_ *gent.ExecutionContext, value json.RawMessage) (
		*gent.OutputValidationResult, error,
	) {
		candidates = append(candidates, string(value))
		if string(value) != right {
			return &gent.OutputValidationResult{Steering: []gent.ContentPart{gent.TextPart(retry)}}, nil
		}
		return &gent.OutputValidationResult{Accepted: true}, nil
	})
	ctx := t.Context()
	task := gent.NewTask(gent.TextPart("Check."))
	task.Instructions = []*gent.ModelMessage{gent.TextParts(gent.ChatMessageTypeSystem, "Policy.")}
	prefix := []*gent.ModelMessage{
		task.Instructions[0], gent.TextParts(gent.ChatMessageTypeSystem, processor.Instructions()),
	}
	steps := genttest.Script{
		genttest.ToolCall{Name: "lookup"},
		genttest.Answer{Text: wrong},
		genttest.Answer{Text: right},
	}
	store := &testStore{codecs: gent.NewCodecRegistry()}
	cfg := &gent.Config{Codecs: store.codecs, Recorder: store, IncludeOutputInstructions: true}
	h := genttest.NewHarness(t, steps)
	failure := errors.New("worker interrupted")
	h.At(genttest.BeforeModelCall(3)).FailOnce(failure)
	cfg.Runtime = h.Runtime()
	cfg.ToolChain = toolchain.New().RegisterTool(gent.DefineTool("lookup",
		func(context.Context, gent.LoopData, map[string]any) (*gent.ToolExecutionResponse, error) {
			return &gent.ToolExecutionResponse{
				Status: gent.ToolExecuted, Parts: []gent.ContentPart{gent.TextPart(right)},
			}, nil
		}).ParameterSchema(nil).MustBuild())
	loop := react.NewLoop(gent.DefaultModelId, processor)
	value, result, err := executor.NewRunner(loop, cfg).Run(ctx, "check", task)
	require.ErrorIs(t, err, failure)
	assert.Nil(t, value)
	assert.Nil(t, result)
	assert.Equal(t, []string{wrong}, candidates)
	h.AssertToolCalls(t, "lookup")
	assert.Equal(t, []genttest.ToolCall{{Name: "lookup", Arguments: "{}"}}, h.ToolCalls())
	replies := h.ToolReplies()
	require.Len(t, replies, 1)
	assert.Equal(t, "lookup", replies[0].Name())
	assert.Equal(t, []gent.ContentPart{gent.TextPart(right)}, replies[0].Parts())
	state := loadWorkerState(t, store)
	id, cursor := state.RunId(), state.LastAppliedEventSequenceNumber()
	assert.Equal(t, []genttest.Call{
		{Operation: genttest.NewTurnCall, RunId: id, Task: task, Instructions: prefix},
	}, h.Calls())

	replacement := genttest.NewHarness(t, steps)
	next := *cfg
	next.Runtime = replacement.Runtime()
	next.ToolChain = nil // The accepted tool result survives removal of the tool.
	worker := executor.NewRunner(loop, &next)
	value, result, err = worker.Resume(ctx, state)
	require.NoError(t, err)
	assert.Equal(t, json.RawMessage(right), value)
	replacement.AssertToolCalls(t)
	replacement.AssertAllResponsesUsed(t)
	assert.Equal(t, []genttest.Call{
		{Operation: genttest.RestoreCall, RunId: id, Cursor: cursor, Task: task, Instructions: prefix},
		{Operation: genttest.ContinueCall, RunId: id},
	}, replacement.Calls())
	view := gent.NewRunView(id)
	for _, row := range store.rows {
		applied, err := view.ApplyStoredBatch(row.Document, &row.Receipt, store.codecs)
		require.NoError(t, err)
		require.Equal(t, &gent.ApplyStateResult{Status: gent.ApplyApplied}, applied)
	}
	var ids []string
	var last *gent.ModelCallRequest
	for _, event := range view.Activity {
		if call, ok := event.Payload.(*gent.BeforeModelCallEvent); ok {
			ids = append(ids, call.ModelCallId)
			last = call.Request
		}
	}
	require.Len(t, ids, 3)
	contextId := view.Activity[0].ContextId
	assert.Equal(t, []string{
		contextId + ":model:1", contextId + ":model:2", contextId + ":model:3",
	}, ids)
	correction := last.Messages[len(last.Messages)-1]
	assert.Equal(t, []gent.ContentPart{gent.TextPart(retry)}, correction.Parts)
	assert.Equal(t, 1, view.Runtime.Stats().GetCounter(gent.SCOutputRejectedTotal))
	restored, err := worker.Restore(ctx, loadWorkerState(t, store))
	require.NoError(t, err)
	require.Equal(t, gent.RestoreReady, restored.Status)
	defer restored.Context.Release()
	got, complete, err := worker.GetLastTurnResult(restored.Context)
	require.NoError(t, err)
	assert.Equal(t, value, got)
	assert.Equal(t, result, complete)
	assert.Equal(t, []string{wrong, right}, candidates)
}
