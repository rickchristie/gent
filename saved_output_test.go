package gent_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
)

// The service can release the database buffer before the caller reads the answer.
func openSavedOutcome(
	t *testing.T, codecs *gent.CodecRegistry, saved *gent.SavedOutcome,
) *gent.Outcome {
	t.Helper()
	document, err := codecs.Marshal(saved)
	if !assert.NoError(t, err) {
		t.FailNow()
	}
	outcome, err := codecs.OpenOutcome(document)
	clear(document)
	if !assert.NoError(t, err) {
		t.FailNow()
	}
	assert.Equal(t, saved.Result, outcome.Result)
	assert.Equal(t, saved.CompletedAt, outcome.CompletedAt)
	return outcome
}

func TestSavedOutputValue(t *testing.T) {
	type input struct {
		steps  genttest.Script
		limits []gent.Limit
	}
	type expected struct{ reply, err string }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	const absent = "gent: saved outcome has no accepted typed value"
	for _, test := range []testCase{
		{"answer", input{steps: genttest.Script{genttest.Answer{Text: "Ready."}}},
			expected{reply: "Ready."}},
		{"paused", input{steps: genttest.Script{genttest.Stop{}}}, expected{err: absent}},
		{"refused", input{steps: genttest.Script{genttest.Refusal{Code: "declined", Text: "No."}}},
			expected{err: absent}},
		{"limit", input{
			steps:  genttest.Script{genttest.CommonEvent{Name: "step"}, genttest.Answer{Text: "Late"}},
			limits: []gent.Limit{{Type: gent.LimitExactKey, Key: gent.SCIterations, MaxValue: 1}},
		}, expected{err: absent}},
	} {
		t.Run(test.name, func(t *testing.T) {
			run := genttest.Record(t, genttest.Scenario{
				Steps: test.input.steps, Limits: test.input.limits,
			})
			if !assert.NoError(t, run.Err) {
				return
			}
			state := run.RunState(t)
			view := run.RunView(t)
			codecs := gent.NewCodecRegistry()
			for _, outcome := range []*gent.SavedOutcome{
				state.CurrentTurnOutcome(), view.Checkpoint.Outcome,
			} {
				if !assert.NotNil(t, outcome) {
					return
				}
				reply, err := gent.SavedOutputValue[string](codecs, outcome)
				assert.Equal(t, test.expected.reply, reply)
				opened := openSavedOutcome(t, codecs, outcome)
				got, textErr := opened.Text()
				assert.Equal(t, test.expected.reply, got)
				if test.expected.err == "" {
					assert.NoError(t, err)
					assert.NoError(t, textErr)
				} else {
					assert.EqualError(t, err, test.expected.err)
					assert.EqualError(t, textErr, test.expected.err)
					answer, err := output.DecodeAnswer[*typedAnswer](opened)
					assert.Nil(t, answer)
					assert.EqualError(t, err, test.expected.err)
				}
			}
		})
	}
}

func TestOpenCanceledOutcome(t *testing.T) {
	store := &recoveryStore{codecs: gent.NewCodecRegistry()}
	loop := contentLoop(func(execCtx *gent.ExecutionContext) (*gent.AgentLoopResult, error) {
		execCtx.Stop()
		return nil, execCtx.Context().Err()
	})
	runner, execCtx := newTestExecution(t, t.Context(), loop,
		&gent.Config{Codecs: store.codecs, Recorder: store})
	_, first, err := runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("First.")))
	if !assert.NoError(t, err) {
		return
	}
	// Replacing a paused turn saves its cancellation alongside the new task.
	_, _, err = runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Replacement.")))
	if !assert.NoError(t, err) {
		return
	}
	opened := openSavedOutcome(t, store.codecs, store.view.Checkpoint.LastOutcome)
	assert.Equal(t, &gent.ExecutionResult{Status: gent.ExecutionFinished, TurnId: first.TurnId,
		TerminationReason: gent.TerminationCanceled}, opened.Result)
	reply, err := opened.Text()
	assert.Equal(t, "", reply)
	assert.EqualError(t, err, "gent: saved outcome has no accepted typed value")
}

func TestOpenOutcomeRejectsInvalidData(t *testing.T) {
	run := genttest.Record(t, genttest.Scenario{})
	if !assert.NoError(t, run.Err) {
		return
	}
	codecs := gent.NewCodecRegistry()
	marshal := func(value any) []byte {
		t.Helper()
		document, err := codecs.Marshal(value)
		if !assert.NoError(t, err) {
			t.FailNow()
		}
		return document
	}
	saved := run.RunState(t).CurrentTurnOutcome()
	document := marshal(saved)
	var damaged map[string]json.RawMessage
	assert.NoError(t, json.Unmarshal(document, &damaged))
	damaged["digest"] = json.RawMessage(`"corrupt"`)
	broken, err := json.Marshal(damaged)
	assert.NoError(t, err)
	missing := *saved
	missing.Value = nil
	stopped := *saved
	stopped.Result = &gent.ExecutionResult{Status: gent.ExecutionPaused, TurnId: saved.Result.TurnId,
		TerminationReason: gent.TerminationStopped}
	type input struct {
		document []byte
		limits   gent.CodecLimits
	}
	type expected struct {
		outcome *gent.Outcome
		err     string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, test := range []testCase{
		{"empty", input{}, expected{err: "gent: invalid encoded JSON"}},
		{"wrong type", input{document: marshal("answer")},
			expected{err: "gent: decoded string, expected gent.SavedOutcome"}},
		{"unsupported", input{document: []byte(`{"formatVersion":3}`)},
			expected{err: "gent: unsupported saved document version 3"}},
		{"digest", input{document: broken}, expected{err: "gent: saved document digest mismatch"}},
		{"size", input{document, gent.CodecLimits{MaxEncodedBytes: 16}},
			expected{err: "gent: encoded value exceeds 16 bytes"}},
		{"no value", input{document: marshal(missing)},
			expected{err: "gent: saved success requires only an accepted value and output"}},
		{"answer on pause", input{document: marshal(stopped)},
			expected{err: "gent: saved non-success outcome cannot contain accepted output"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			reader := gent.NewCodecRegistry(gent.WithCodecLimits(test.input.limits))
			outcome, err := reader.OpenOutcome(test.input.document)
			assert.Equal(t, test.expected.outcome, outcome)
			assert.EqualError(t, err, test.expected.err)
		})
	}
}

func TestSavedJSONWorkerOutcome(t *testing.T) {
	caller, err := output.NewJsonOutput[typedAnswer]()
	if !assert.NoError(t, err) {
		return
	}
	document, err := caller.MarshalSchema()
	if !assert.NoError(t, err) {
		return
	}
	worker, err := output.NewSchemaOutputFromJSON[json.RawMessage](document)
	if !assert.NoError(t, err) {
		return
	}
	workerChecks, callerChecks := 0, 0
	worker.SetCustomValidator("worker", func(*gent.ExecutionContext, json.RawMessage) (
		*gent.OutputValidationResult, error,
	) {
		workerChecks++
		return &gent.OutputValidationResult{Accepted: true}, nil
	})
	caller.SetCustomValidator("caller", func(*gent.ExecutionContext, typedAnswer) (
		*gent.OutputValidationResult, error,
	) {
		callerChecks++
		return nil, errors.New("the caller cannot validate an accepted result again")
	})
	const candidate = `{"id":18446744073709551615,"labels":["saved"]}`
	model := &contentModel{replies: correctionReplies(candidate)}
	store := &recoveryStore{codecs: gent.NewCodecRegistry()}
	runner, execCtx := newTestExecution(t, t.Context(), react.NewLoop(gent.DefaultModelId, worker),
		&gent.Config{
			Runtime: tt.Runtime(model),
			Codecs:  store.codecs, Recorder: store})
	value, _, err := runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Read the record.")))
	if !assert.NoError(t, err) {
		return
	}
	assert.Equal(t, json.RawMessage(candidate), value)
	execCtx.Release()

	// The reader has a new registry and no Runner. Read the archive and the recovery snapshot.
	codecs := gent.NewCodecRegistry()
	load, err := codecs.UnmarshalRunState(store.runStateSnapshot)
	if !assert.NoError(t, err) || !assert.Equal(t, gent.RunStateReady, load.Status) {
		return
	}
	want := typedAnswer{ID: 18446744073709551615, Labels: []string{"saved"}}
	for _, outcome := range []*gent.SavedOutcome{
		store.view.Checkpoint.Outcome, load.State.LastCompletedTurnOutcome(),
	} {
		got, err := caller.DecodeSaved(codecs, outcome)
		if !assert.NoError(t, err) || !assert.Equal(t, want, got) {
			return
		}
		got.Labels[0] = "edited"
		again, err := output.DecodeSavedJSON[typedAnswer](codecs, outcome)
		assert.NoError(t, err)
		assert.Equal(t, want, again)
		original, err := gent.SavedOutputValue[json.RawMessage](codecs, outcome)
		assert.NoError(t, err)
		assert.Equal(t, value, original)

		opened := openSavedOutcome(t, codecs, outcome)
		reply, err := opened.Text()
		assert.Equal(t, "", reply)
		assert.EqualError(t, err, fmt.Sprintf("gent: saved output has type %T, expected string", value))
		answer, err := output.DecodeAnswer[*typedAnswer](opened)
		if !assert.NoError(t, err) || !assert.Equal(t, &want, answer) {
			return
		}
		answer.Labels[0] = "edited"
		fresh, err := output.DecodeAnswer[typedAnswer](opened)
		assert.NoError(t, err)
		assert.Equal(t, want, fresh)
	}
	assert.Len(t, model.requests, 1)
	assert.Equal(t, 1, workerChecks)
	assert.Equal(t, 0, callerChecks)
}
