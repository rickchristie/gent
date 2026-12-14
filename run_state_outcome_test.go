package gent_test

import (
	"testing"

	"github.com/rickchristie/gent"
	"github.com/stretchr/testify/assert"
)

func TestRunStateTurnOutcomes(t *testing.T) {
	store := &recoveryStore{codecs: gent.NewCodecRegistry()}
	calls, resumeStart := 0, 0
	loop := contentLoop(func(execCtx *gent.ExecutionContext) (*gent.AgentLoopResult, error) {
		calls++
		switch calls {
		case 1:
			return acceptRootOutput(execCtx, "First answer.")
		case 2:
			execCtx.Stop()
			return nil, execCtx.Context().Err()
		case 3:
			// Continue can reenter Next before it accepts another checkpoint. Finish one
			// iteration so we can also inspect an accepted checkpoint after the pause.
			resumeStart = len(store.batches)
			return &gent.AgentLoopResult{Action: gent.LAContinue}, nil
		case 4:
			return acceptRootOutput(execCtx, "Second answer.")
		default:
			return &gent.AgentLoopResult{Action: gent.LATerminate,
				TerminationReason: gent.TerminationRefused,
				Refusal:           &gent.ModelRefusal{Code: "declined"}}, nil
		}
	})
	runner, execCtx := newTestExecution(t, t.Context(), loop,
		&gent.Config{Recorder: store, Codecs: store.codecs})

	// Use the independently replayed archive for complete expected values, including exact
	// completion times and encoded output. Readers below need only the stored state and rows.
	_, result, err := runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("First task.")))
	if !assert.NoError(t, err) {
		return
	}
	first := store.view.Checkpoint.Outcome
	assert.Equal(t, result, first.Result)
	firstEnd, firstSnapshot := len(store.batches), store.runStateSnapshot

	_, result, err = runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Second task.")))
	if !assert.NoError(t, err) {
		return
	}
	pause := store.view.Checkpoint.Outcome
	assert.Equal(t, result, pause.Result)
	assert.Equal(t, gent.ExecutionPaused, result.Status)
	pauseEnd, pauseSnapshot := len(store.batches), store.runStateSnapshot

	_, result, err = runner.Continue(execCtx)
	if !assert.NoError(t, err) {
		return
	}
	second := store.view.Checkpoint.Outcome
	assert.Equal(t, result, second.Result)
	assert.Equal(t, pause.Result.TurnId, result.TurnId)
	secondEnd := len(store.batches)

	_, result, err = runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Third task.")))
	if !assert.NoError(t, err) {
		return
	}
	refusal := store.view.Checkpoint.Outcome
	assert.Equal(t, result, refusal.Result)
	assert.Equal(t, gent.TerminationRefused, result.TerminationReason)

	type input struct {
		snapshot []byte
		start    int
		end      int
	}
	type expected struct{ current, completed *gent.SavedOutcome }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, test := range []testCase{
		{"empty", input{}, expected{}},
		{"first running", input{end: firstEnd - 1}, expected{}},
		{"first finished", input{end: firstEnd}, expected{first, first}},
		{"second running", input{firstSnapshot, firstEnd, pauseEnd - 1}, expected{nil, first}},
		{"second paused", input{end: pauseEnd}, expected{pause, first}},
		{"continue started", input{pauseSnapshot, pauseEnd, resumeStart}, expected{pause, first}},
		{"resumed", input{pauseSnapshot, pauseEnd, secondEnd - 1}, expected{nil, first}},
		{"second finished", input{pauseSnapshot, pauseEnd, secondEnd}, expected{second, second}},
		{"full replay", input{end: secondEnd}, expected{second, second}},
		{"refused", input{end: len(store.batches)}, expected{refusal, refusal}},
	} {
		t.Run(test.name, func(t *testing.T) {
			codecs := gent.NewCodecRegistry()
			state := gent.NewRunState(execCtx.RunId())
			if test.input.snapshot != nil {
				load, err := codecs.UnmarshalRunState(test.input.snapshot)
				if !assert.NoError(t, err) || !assert.Equal(t, gent.RunStateReady, load.Status) {
					return
				}
				state = load.State
			}
			for _, row := range store.batches[test.input.start:test.input.end] {
				applied, err := state.ApplyStoredBatch(row, nil, codecs)
				if !assert.NoError(t, err) || !assert.Equal(t,
					&gent.ApplyStateResult{Status: gent.ApplyApplied}, applied) {
					return
				}
			}
			assert.Equal(t, test.expected, expected{
				state.CurrentTurnOutcome(), state.LastCompletedTurnOutcome(),
			})
		})
	}
}
