package gent_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
)

func TestSavedOutputValue(t *testing.T) {
	type input struct{ steps genttest.Script }
	type expected struct{ reply, err string }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	const absent = "gent: saved outcome has no accepted typed value"
	for _, test := range []testCase{
		{"answer", input{genttest.Script{genttest.Answer{Text: "Ready."}}},
			expected{reply: "Ready."}},
		{"paused", input{genttest.Script{genttest.Stop{}}}, expected{err: absent}},
		{"refused", input{genttest.Script{genttest.Refusal{Code: "declined", Text: "No."}}},
			expected{err: absent}},
	} {
		t.Run(test.name, func(t *testing.T) {
			run := genttest.Record(t, genttest.Scenario{Steps: test.input.steps})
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
				if test.expected.err == "" {
					assert.NoError(t, err)
				} else {
					assert.EqualError(t, err, test.expected.err)
				}
			}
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
	runner, execCtx := newTestExecution(t, t.Context(), react.NewWithOutput(model, worker),
		&gent.Config{Codecs: store.codecs, Recorder: store})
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
	}
	assert.Len(t, model.requests, 1)
	assert.Equal(t, 1, workerChecks)
	assert.Equal(t, 0, callerChecks)
}
