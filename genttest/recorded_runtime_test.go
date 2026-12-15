package genttest_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func fullState(t *testing.T, store *testStore) *gent.RunState {
	t.Helper()
	state := gent.NewRunState(store.rows[0].Batch(t, store.codecs).RunId)
	for _, row := range store.rows {
		applied, err := state.ApplyStoredBatch(row.Document, &row.Receipt, store.codecs)
		require.NoError(t, err)
		require.Equal(t, &gent.ApplyStateResult{Status: gent.ApplyApplied}, applied)
	}
	return state
}

func TestRecordedDynamicOutput(t *testing.T) {
	inferred, err := output.NewJsonOutput[policyDecision]()
	require.NoError(t, err)
	document, err := inferred.MarshalSchema()
	require.NoError(t, err)
	const exact = `{"id":9007199254740993}`
	type input struct {
		document json.RawMessage
		answer   string
	}
	type expected struct {
		value any
		other json.RawMessage
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []testCase{
		{"text", input{nil, "  Approved.  "}, expected{"  Approved.  ", document}},
		{"structured", input{document, exact}, expected{json.RawMessage(exact), nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			processor, err := output.NewDynamicOutput(tc.in.document)
			require.NoError(t, err)
			h := genttest.NewHarness(t, genttest.Script{genttest.Answer{Text: tc.in.answer}})
			store := &testStore{codecs: gent.NewCodecRegistry()}
			loop := react.NewLoop(gent.DefaultModelId, processor)
			runner := executor.NewRunner(loop, &gent.Config{
				Runtime: h.Runtime(), Recorder: store, Codecs: store.codecs, IncludeOutputInstructions: true,
			})
			var worker executor.RecordedRunner = runner.Recorded()
			ctx := t.Context()
			result, err := worker.Run(ctx, "review", gent.NewTask(gent.TextPart("Review.")))
			require.NoError(t, err)
			state := fullState(t, store)
			outcome := state.CurrentTurnOutcome()
			require.Equal(t, gent.ExecutionFinished, result.Status)
			assert.Equal(t, result, outcome.Result)
			encoded, err := store.codecs.Encode(tc.want.value)
			require.NoError(t, err)
			assert.Equal(t, &encoded, outcome.Value)
			assert.Equal(t, []*gent.ModelMessage{
				gent.TextParts(gent.ChatMessageTypeSystem, processor.Instructions()),
				gent.TextParts(gent.ChatMessageTypeHuman, "Review."),
			}, h.ModelRequests(gent.DefaultModelId)[0].Messages)
			// The worker interface must not turn a saved output type mismatch into a success.
			other, err := output.NewDynamicOutput(tc.want.other)
			require.NoError(t, err)
			incompatible := executor.NewRunner(react.NewLoop(gent.DefaultModelId, other),
				&gent.Config{Runtime: h.Runtime()})
			failed, err := incompatible.Restore(ctx, state)
			require.NoError(t, err)
			assert.Equal(t, gent.RestoreIncompatible, failed.Status)
			assert.Nil(t, failed.Context)
			restored, err := runner.Restore(ctx, state)
			require.NoError(t, err)
			require.Equal(t, gent.RestoreReady, restored.Status)
			defer restored.Context.Release()
			got, complete, err := runner.GetLastTurnResult(restored.Context)
			require.NoError(t, err)
			assert.Equal(t, tc.want.value, got)
			assert.Equal(t, result, complete)
			h.AssertModelCalls(t, gent.DefaultModelId, 1)
			h.AssertAllResponsesUsed(t)
		})
	}
}

func TestInvalidDynamicSchema(t *testing.T) {
	type input struct{ document json.RawMessage }
	type expected struct {
		processor *output.DynamicOutput
		err       error
	}
	type testCase struct {
		name string
		in   input
	}
	for _, tc := range []testCase{
		{"empty", input{json.RawMessage{}}},
		{"json null", input{json.RawMessage("null")}},
		{"unsupported type", input{json.RawMessage(`{"type":"currency"}`)}},
		{"damaged", input{json.RawMessage("{")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := output.NewSchemaOutputFromJSON[json.RawMessage](tc.in.document)
			require.Error(t, err)
			want := expected{nil, err}
			got, err := output.NewDynamicOutput(tc.in.document)
			assert.Equal(t, want.processor, got)
			assert.EqualError(t, err, want.err.Error())
		})
	}
}

func TestRecordedRequiresRecorder(t *testing.T) {
	h := genttest.NewHarness(t)
	run := genttest.Record(t, genttest.Scenario{})
	state := run.RunState(t)
	cursor := state.LastAppliedEventSequenceNumber()
	runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
		&gent.Config{Runtime: h.Runtime()})
	worker := runner.Recorded()
	const failure = "gent: recorded execution requires Config.Recorder"
	result, err := worker.Run(t.Context(), "missing", gent.NewTask(gent.TextPart("Check.")))
	assert.Nil(t, result)
	assert.EqualError(t, err, failure)
	result, err = worker.Resume(t.Context(), state)
	assert.Nil(t, result)
	assert.EqualError(t, err, failure)
	h.AssertOperations(t)
	h.AssertModelCallOrder(t)
	assert.Equal(t, cursor, state.LastAppliedEventSequenceNumber())
	restored, err := runner.Restore(t.Context(), state)
	require.NoError(t, err)
	require.Equal(t, gent.RestoreReady, restored.Status)
	restored.Context.Release()
}

func TestRecordedWorkerResumesCorrection(t *testing.T) {
	const right = `{"id":9007199254740993}`
	const wrong = `{"id":"x"}`
	document := json.RawMessage(`{"type":"object","properties":{"id":{"type":"integer"}},
		"required":["id"]}`)
	steps := genttest.Script{
		genttest.Answer{Text: wrong, Call: gent.ModelCall{Provider: "old", Model: "small"},
			Usage: gent.GenerationInfo{InputTokens: 5, OutputTokens: 2}},
		genttest.Answer{Text: right, Call: gent.ModelCall{Provider: "new", Model: "large"},
			Usage: gent.GenerationInfo{InputTokens: 11, OutputTokens: 3}},
	}
	type input struct {
		load func(*testing.T, *testStore) *gent.RunState
	}
	type expected struct {
		usage []gent.ModelUsage
		value json.RawMessage
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	want := expected{[]gent.ModelUsage{
		{Provider: "new", Model: "large", InputTokens: 11, OutputTokens: 3},
		{Provider: "old", Model: "small", InputTokens: 5, OutputTokens: 2},
	}, json.RawMessage(right)}
	for _, tc := range []testCase{
		{"batches", input{fullState}, want},
		{"snapshot and tail", input{loadWorkerState}, want},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			store := &testStore{codecs: gent.NewCodecRegistry()}
			build := func(runtime *gent.Runtime) executor.RecordedRunner {
				out, err := output.NewDynamicOutput(document)
				require.NoError(t, err)
				loop := react.NewLoop("reviewer", out)
				return executor.NewRunner(loop, &gent.Config{
					Runtime: runtime, Codecs: store.codecs, Recorder: store,
				}).Recorded()
			}
			first := genttest.NewHarness(t)
			first.ForModel("reviewer").Respond(steps...)
			failure := errors.New("lease expired")
			first.ForModel("reviewer").At(genttest.BeforeModelCall(2)).FailOnce(failure)
			task := gent.NewTask(gent.TextPart("Review"))
			result, err := build(first.Runtime()).Run(ctx, "job", task)
			require.ErrorIs(t, err, failure)
			require.Nil(t, result)
			first.AssertModelCalls(t, "reviewer", 1)
			state := tc.in.load(t, store)
			cursor := state.LastAppliedEventSequenceNumber()
			require.Nil(t, state.CurrentTurnOutcome())
			assert.Equal(t, 1, state.Stats().GetCounter(gent.SCOutputRejectedTotal))
			second := genttest.NewHarness(t)
			second.ForModel("reviewer").Respond(steps...)
			result, err = build(second.Runtime()).Resume(ctx, state)
			require.NoError(t, err)
			require.Equal(t, gent.ExecutionFinished, result.Status)
			second.AssertOperations(t, genttest.RestoreCall, genttest.ContinueCall)
			second.AssertRestoreCursor(t, cursor)
			second.AssertModelCalls(t, "reviewer", 1)
			second.AssertAllResponsesUsed(t)
			completed := fullState(t, store)
			outcome := completed.CurrentTurnOutcome()
			assert.Equal(t, result, outcome.Result)
			value, err := gent.SavedOutputValue[json.RawMessage](store.codecs, outcome)
			require.NoError(t, err)
			assert.Equal(t, tc.want, expected{gent.ModelUsages(completed.Stats()), value})
			assert.Equal(t, 1, completed.Stats().GetCounter(gent.SCOutputRejectedTotal))
		})
	}
}

// The restarted loop requests the accepted operation under a role that no longer exists.
// Gent must find its response before consulting the new registry or advancing any script.
func TestRecordedCustomLoopReusesAcceptedCalls(t *testing.T) {
	steps := genttest.Script{
		genttest.Answer{Text: "Plan", Call: gent.ModelCall{Provider: "old", Model: "first"},
			Usage: gent.GenerationInfo{InputTokens: 6, OutputTokens: 3}},
		genttest.Answer{Text: "Result", Call: gent.ModelCall{Provider: "new", Model: "second"},
			Usage: gent.GenerationInfo{InputTokens: 9, OutputTokens: 4}},
	}
	type input struct {
		load func(*testing.T, *testStore) *gent.RunState
	}
	type expected struct {
		value string
		usage []gent.ModelUsage
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	want := expected{"Plan / Result", []gent.ModelUsage{
		{Provider: "new", Model: "second", InputTokens: 9, OutputTokens: 4},
		{Provider: "old", Model: "first", InputTokens: 6, OutputTokens: 3},
	}}
	for _, tc := range []testCase{
		{"batches", input{fullState}, want},
		{"snapshot and tail", input{loadWorkerState}, want},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			store := &testStore{codecs: gent.NewCodecRegistry()}
			build := func(h *genttest.Harness, loop workflow) executor.RecordedRunner {
				h.ForModel("writer").Respond(steps...)
				return executor.NewRunner(loop, &gent.Config{
					Recorder: store, Runtime: h.Runtime(), Codecs: store.codecs,
				}).Recorded()
			}
			first := genttest.NewHarness(t)
			worker := build(first, func(execCtx *gent.ExecutionContext) (string, error) {
				if _, err := ask(execCtx, "writer", "plan", "Plan"); err != nil {
					return "", err
				}
				execCtx.Stop()
				return "", execCtx.Context().Err()
			})
			paused, err := worker.Run(ctx, "work", gent.NewTask(gent.TextPart("Review.")))
			require.NoError(t, err)
			require.Equal(t, gent.ExecutionPaused, paused.Status)
			first.AssertModelCallOrder(t, "writer")
			state := tc.in.load(t, store)
			assert.Equal(t, tc.want.usage[1:], gent.ModelUsages(state.Stats()))
			second := genttest.NewHarness(t)
			worker = build(second, func(execCtx *gent.ExecutionContext) (string, error) {
				plan, err := ask(execCtx, "removed", "plan", "Plan")
				if err != nil {
					return "", err
				}
				answer, err := ask(execCtx, "writer", "finish", plan)
				return plan + " / " + answer, err
			})
			complete, err := worker.Resume(ctx, state)
			require.NoError(t, err)
			require.Equal(t, gent.ExecutionFinished, complete.Status)
			second.AssertOperations(t, genttest.RestoreCall, genttest.ContinueCall)
			second.AssertModelCallOrder(t, "writer")
			second.AssertAllResponsesUsed(t)
			got := fullState(t, store)
			value, err := gent.SavedOutputValue[string](store.codecs, got.CurrentTurnOutcome())
			require.NoError(t, err)
			assert.Equal(t, tc.want, expected{value, gent.ModelUsages(got.Stats())})
		})
	}
}

func TestUnacceptedResponseCanRunAgain(t *testing.T) {
	steps := genttest.Script{genttest.Answer{Text: "OK", Usage: gent.GenerationInfo{InputTokens: 6}}}
	first := genttest.NewHarness(t, steps)
	failure := errors.New("terminal save rejected")
	first.At(genttest.BeforeSave(3)).FailOnce(failure)
	store := &testStore{codecs: gent.NewCodecRegistry()}
	build := func(h *genttest.Harness) executor.RecordedRunner {
		loop := react.NewLoop(gent.DefaultModelId, output.NewTextOutput())
		return executor.NewRunner(loop, &gent.Config{
			Recorder: store, Runtime: h.Runtime(), Codecs: store.codecs,
		}).Recorded()
	}
	ctx := t.Context()
	result, err := build(first).Run(ctx, "work", gent.NewTask(gent.TextPart("Answer")))
	require.ErrorIs(t, err, failure)
	require.Nil(t, result)
	first.AssertAllResponsesUsed(t)
	state := fullState(t, store)
	assert.Equal(t, 0, state.Stats().GetCounter(gent.SCInputTokens))
	next := genttest.NewHarness(t, steps)
	result, err = build(next).Resume(ctx, state)
	require.NoError(t, err)
	require.Equal(t, gent.ExecutionFinished, result.Status)
	next.AssertModelCalls(t, gent.DefaultModelId, 1)
	next.AssertAllResponsesUsed(t)
	completed := fullState(t, store)
	assert.Equal(t, 6, completed.Stats().GetCounter(gent.SCInputTokens))
}
