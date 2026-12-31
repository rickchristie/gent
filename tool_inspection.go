package gent

import core "github.com/rickchristie/gent/internal/core"

// ToolCallStatus is derived from accepted technical evidence. The application interprets
// the business outcome, including whether an executed operation changed anything.
type ToolCallStatus = core.ToolCallStatus

const (
	// ToolCallPending means preparation has no accepted outcome yet.
	ToolCallPending ToolCallStatus = core.ToolCallPending
	// ToolCallExecuted means the tool supplied an accepted execution result.
	ToolCallExecuted ToolCallStatus = core.ToolCallExecuted
	// ToolCallBlocked means the operation was denied.
	ToolCallBlocked ToolCallStatus = core.ToolCallBlocked
	// ToolCallInvalidArguments means input validation rejected the operation.
	ToolCallInvalidArguments ToolCallStatus = core.ToolCallInvalidArguments
	// ToolCallFailed means the call failed and its external effect can be unknown.
	ToolCallFailed ToolCallStatus = core.ToolCallFailed
	// ToolCallNotStarted means recovery established that the operation did not start.
	ToolCallNotStarted ToolCallStatus = core.ToolCallNotStarted
	// ToolCallUnresolved means recovery could not determine the outcome.
	ToolCallUnresolved ToolCallStatus = core.ToolCallUnresolved
	// ToolCallRecoveryFailed means the recovery check failed.
	ToolCallRecoveryFailed ToolCallStatus = core.ToolCallRecoveryFailed
)

// ToolCall is a read-only view of one logical operation. Result excludes steering and
// rejected returns. Record holds private evidence and is absent for pending operations.
type ToolCall = core.ToolCall

// ToolCalls is a read-only sequence of logical calls in source order.
// RunView.ToolCalls covers the accepted archive. CompactionSession.ToolCalls sees only the
// supplied selection. Reordering that selection cannot change which call was last. Parallel
// request order cannot prove the order of external effects.
//
// Use Named with current and retired names to examine possible writes. Last includes failed
// and pending attempts. LastExecuted can include a recovered result. Only the application can
// tell whether that result represents business success or whether a policy is still current.
type ToolCalls = core.ToolCalls

// ToolInputValue decodes the saved post-Hook input. Missing input or codecs return an error.
func ToolInputValue[T any](codecs *CodecRegistry, call *ToolCall) (T, error) {
	return core.ToolInputValue[T](codecs, call)
}
