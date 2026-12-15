package gent

import (
	"errors"
	"fmt"
	"time"
)

// Outcome is a read-only completion or pause opened by [CodecRegistry.OpenOutcome].
// Check Result.Status and Result.TerminationReason before reading an answer.
// Persist the original SavedOutcome. The registry belongs to the reader.
type Outcome struct {
	Result      *ExecutionResult
	CompletedAt time.Time

	codecs *CodecRegistry
	value  *EncodedValue
}

// OpenOutcome reads StoredOutcome.Document from [CodecRegistry.PrepareSave] or a standalone
// SavedOutcome written by [CodecRegistry.Marshal].
// It checks the document and the same outcome rules as checkpoint replay. It keeps the
// registry for later answer reads so callers can inspect the result without decoding the
// typed value. Opening an outcome does not replay a run or open any attachments.
func (r *CodecRegistry) OpenOutcome(document []byte) (*Outcome, error) {
	var saved SavedOutcome
	if err := r.Unmarshal(document, &saved); err != nil {
		return nil, err
	}
	if err := validateSavedOutcome(&saved); err != nil {
		return nil, err
	}
	return BindOutcome(r, &saved), nil
}

// BindOutcome also serves readers that already have a SavedOutcome from a checkpoint.
// They need only the encoded value and can skip a second document round trip.
func BindOutcome(codecs *CodecRegistry, saved *SavedOutcome) *Outcome {
	if saved == nil {
		return nil
	}
	return &Outcome{
		Result: saved.Result, CompletedAt: saved.CompletedAt, codecs: codecs, value: saved.Value,
	}
}

// Text returns the accepted string. A missing answer or a different saved type returns an
// error. Display text in Result.Output and refusal details are never used as an answer.
func (o *Outcome) Text() (string, error) {
	return OutcomeValue[string](o)
}

// OutcomeValue decodes on each read so mutable answers have independent ownership.
// A file reference needs the Runner's store and context. Never expose the private storage
// representation, even to a caller asking for any.
func OutcomeValue[T any](outcome *Outcome) (T, error) {
	var zero T
	if outcome == nil || outcome.value == nil {
		return zero, errors.New("gent: saved outcome has no accepted typed value")
	}
	decoded, err := outcome.codecs.Decode(*outcome.value)
	if err != nil {
		return zero, fmt.Errorf("gent: decode saved output: %w", err)
	}
	if _, referenced := decoded.(attachmentOutput); referenced {
		return zero, errors.New("gent: saved output requires an attachment store. " +
			"Use Runner.GetLastTurnResult on the restored turn")
	}
	return OutputAs[T](decoded)
}
