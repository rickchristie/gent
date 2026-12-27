package gent

import (
	core "github.com/rickchristie/gent/internal/core"
)

// UsefulSteering checks for useful user-message content. Tool protocol parts cannot serve as
// correction instructions. Media can supply a reference example without being converted to text.
func UsefulSteering(parts []ContentPart) bool {
	return core.UsefulSteering(parts)
}

// AcceptOutput freezes a validated typed value and its delivery content into one loop result.
// Callers do not decode or assert T. The runner saves this result before it returns T to its
// caller.
// Result codecs must be registered during setup, before model calls or application effects.
func AcceptOutput[T any](
	execCtx *ExecutionContext,
	result *OutputResult[T],
	source *ContentSource,
) (
	*AgentLoopResult,
	error,
) {
	return core.AcceptOutput[T](execCtx, result, source)
}

// OutputValue decodes a saved successful result directly as T. It does not call the processor or
// validator. A nil pointer is a valid T; a missing typed value is a different, invalid saved state.
func OutputValue[T any](execCtx *ExecutionContext) (T, error) {
	return core.OutputValue[T](execCtx)
}

// Outcome is a read-only completion or pause opened by [CodecRegistry.OpenOutcome].
// Check Result.Status and Result.TerminationReason before calling [Outcome.Text] or
// output.DecodeAnswer. Use Outcome.RestoreLoopData with the document from PrepareSave
// to read the private root data accepted with this result.
type Outcome = core.Outcome

// SavedOutputValue decodes the accepted value as T without an execution context. Use the codec
// registrations that wrote the result. A missing outcome or value returns an error. A saved nil
// pointer or interface can return nil with no error. No model, validator, or file store runs.
//
// For a worker that saved json.RawMessage, use output.DecodeSavedJSON to decode the document
// into another Go type. For values that require file bytes, use Runner.GetLastTurnResult.
func SavedOutputValue[T any](codecs *CodecRegistry, outcome *SavedOutcome) (T, error) {
	return core.OutcomeValue[T](core.BindOutcome(codecs, outcome))
}
