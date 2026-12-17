package genttest_test

import (
	"testing"
	"time"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOutcomeCase(t *testing.T) {
	type input struct{ fault genttest.OutcomeFault }
	type expected struct {
		text, textErr string
		value         any
		valueErr      string
	}
	type testCase struct {
		in   input
		want expected
	}
	const missing = "gent: saved outcome has no accepted typed value"
	const unknown = `gent: decode saved output: gent: unknown codec "genttest/replay-case"`
	for _, tc := range []testCase{
		{input{genttest.MissingAnswer}, expected{textErr: missing, valueErr: missing}},
		{input{genttest.UnknownAnswerCodec}, expected{textErr: unknown, valueErr: unknown}},
		{input{genttest.WrongAnswerType}, expected{
			textErr: "gent: saved output has type int, expected string", value: 99,
		}},
		{input{genttest.BlankAnswer}, expected{text: "  ", value: "  "}},
	} {
		t.Run(string(tc.in.fault), func(t *testing.T) {
			start := time.Now()
			outcome := genttest.OutcomeCase(t, tc.in.fault)
			require.NotNil(t, outcome)
			require.NotNil(t, outcome.Result)
			require.NotEmpty(t, outcome.Result.TurnId)
			assert.False(t, outcome.CompletedAt.Before(start))
			assert.Equal(t, &gent.ExecutionResult{
				Status: gent.ExecutionFinished, TurnId: outcome.Result.TurnId,
				TerminationReason: gent.TerminationSuccess,
				Output:            []gent.ContentPart{gent.TextPart("OK")},
			}, outcome.Result)

			text, err := outcome.Text()
			assert.Equal(t, tc.want.text, text)
			if tc.want.textErr == "" {
				assert.NoError(t, err)
			} else {
				assert.EqualError(t, err, tc.want.textErr)
			}
			// A different type is still a readable answer. Missing data and an unavailable
			// codec must fail even when the consumer accepts any Go value.
			value, err := output.DecodeAnswer[any](outcome)
			assert.Equal(t, tc.want.value, value)
			if tc.want.valueErr == "" {
				assert.NoError(t, err)
			} else {
				assert.EqualError(t, err, tc.want.valueErr)
			}
		})
	}
}

func TestOutcomeCaseRejectsUnknownFault(t *testing.T) {
	assert.PanicsWithValue(t, `genttest: unknown outcome fault "typo"`, func() {
		genttest.OutcomeCase(rejectedFixture{t}, "typo")
	})
}
