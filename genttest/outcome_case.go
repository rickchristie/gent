package genttest

import (
	"testing"

	"github.com/rickchristie/gent"
)

// OutcomeFault selects the answer condition an application receives after a successful turn.
type OutcomeFault string

const (
	// MissingAnswer omits the typed value from an in-memory success. Text returns an error.
	MissingAnswer OutcomeFault = "missing_answer"
	// UnknownAnswerCodec saves the answer with an application codec absent from the reader.
	UnknownAnswerCodec OutcomeFault = "unknown_answer_codec"
	// WrongAnswerType saves the integer 99. Text returns a type error.
	WrongAnswerType OutcomeFault = "wrong_answer_type"
	// BlankAnswer returns two spaces from Text so the application can test its blank reply rule.
	BlankAnswer OutcomeFault = "blank_answer"
)

// OutcomeCase returns a new outcome marked as a successful turn. The original display
// text stays in Result.Output so a test can detect use of that text in place of the answer.
// Use [Record] for valid answers, pauses and refusals.
func OutcomeCase(t testing.TB, fault OutcomeFault) *gent.Outcome {
	t.Helper()
	writer := gent.NewCodecRegistry()
	run := Record(t, Scenario{Codecs: writer})
	check(t, run.Err)
	accepted := run.Outcome(t)

	var answer any
	switch fault {
	case MissingAnswer:
		// OpenOutcome rejects a saved success without a value. Only an application that
		// constructs an incomplete result in memory can pass this case to a consumer.
		return &gent.Outcome{Result: accepted.Result, CompletedAt: accepted.CompletedAt}
	case UnknownAnswerCodec:
		check(t, writer.Register(caseValue(""), caseCodec{}))
		answer = caseValue(run.Value)
	case WrongAnswerType:
		answer = 99
	case BlankAnswer:
		answer = "  "
	default:
		t.Fatalf("genttest: unknown outcome fault %q", fault)
	}

	value, err := writer.Encode(answer)
	check(t, err)
	document, err := writer.Marshal(&gent.SavedOutcome{
		Result: accepted.Result, CompletedAt: accepted.CompletedAt, Value: &value,
	})
	check(t, err)
	// A fresh reader can open the result even when it cannot decode the answer.
	outcome, err := gent.NewCodecRegistry().OpenOutcome(document)
	check(t, err)
	return outcome
}
