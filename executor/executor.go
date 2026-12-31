// Package executor runs agent loops with one recoverable conversation per ExecutionContext.
package executor

import (
	"context"

	"github.com/rickchristie/gent"
	core "github.com/rickchristie/gent/internal/core"
)

// Runner binds a Loop and shared execution configuration. It owns admission, recovery, limits,
// savepoints, and attempt cleanup. Configure the Loop and Config before use; their services must
// support concurrent use when one Runner serves separate conversations.
type Runner[T any] struct {
	worker *core.Runner[T]
}

// NewRunner binds the Loop and read-only configuration. NewExecutionContext or Restore validates
// and resolves configuration before execution. Zero Config fields select documented defaults.
func NewRunner[T any](loop gent.Loop[T], config *gent.Config) *Runner[T] {
	return &Runner[T]{worker: core.NewRunner(loop, config)}
}

// Run creates a new conversation, calls NewTurn once and releases the context before returning.
// Each call starts a new run, even with the same name. Configure a Recorder to recover accepted
// work after a pause or interruption. Use Resume for a task that was already admitted.
// To keep the conversation in memory, use NewExecutionContext and NewTurn directly.
func (runner *Runner[T]) Run(
	ctx context.Context, name string, task *gent.Task,
) (T, *gent.ExecutionResult, error) {
	return core.RunOnce(ctx, runner.worker, name, task)
}

// Resume restores accepted state, calls Continue once and releases the context before returning.
// It never submits a task. A completed turn returns zero T, ExecutionNoActiveTurn and nil error.
// A successful restore consumes state even if Continue fails. Reload the latest accepted state
// before another attempt.
//
// A rejected restore returns zero T, nil result and an error wrapping gent.ErrInvalidArchive or
// gent.ErrIncompatibleCheckpoint. Use Restore directly to inspect the typed restore status or
// keep the context for later turns.
func (runner *Runner[T]) Resume(
	ctx context.Context, state *gent.RunState,
) (T, *gent.ExecutionResult, error) {
	return core.ResumeOnce(ctx, runner.worker, state)
}

// NewExecutionContext creates a conversation and its task-independent LoopData. It does not admit
// a task or call the model. NewTurn supplies the first task. Release the context when its owner no
// longer needs it. The owner's cancellation ends the attempt; restore accepted state to continue.
func (runner *Runner[T]) NewExecutionContext(
	ctx context.Context, name string,
) (*gent.ExecutionContext, error) {
	return runner.worker.NewExecutionContext(ctx, name)
}

// Restore prepares a conversation from accepted RunState without executing the Loop, recovering
// tools, resetting turn fields, or processing completed output. Ready transfers state ownership
// to the returned context. Other results and failures leave ownership with the caller.
//
// Correctly stored complete SaveBatch values restore the same logical state through full replay
// or a RunStateSnapshot plus its accepted tail. This includes custom data, continuation, counters,
// history, output, and recovery evidence. Continue resumes an unfinished turn; NewTurn accepts new
// input. Future model output can differ, and unfinished external work uses managed recovery.
func (runner *Runner[T]) Restore(
	ctx context.Context, state *gent.RunState,
) (*gent.RestoreResult, error) {
	return runner.worker.Restore(ctx, state)
}

// NewTurn accepts and executes the first or a later task in this conversation. It saves the input,
// effective instructions, and declared turn reset before dependent work. It keeps run counters,
// custom run data, active history, and the last completed result. Busy does not admit a task.
// An idle unfinished turn is recovered as needed, then canceled in the same save as new admission.
// Recovery accounts for possible external effects without running queued actions to finish the
// old task. Its cancellation becomes the last completed outcome. NewTurn returns the result of
// the new task. New turn limits start at admission. An exhausted run limit still applies.
//
// If admission is uncertain, read the accepted head under the application's writer lease.
// Continue the new turn if it was admitted. Submitting it again could cancel it and run a
// second copy. If the transition did not commit, the prior turn remains available.
//
// Use [gent.ValidateTask] to reject invalid input before queuing work. NewTurn always checks the
// task again before admission. Only the first task can set initial LoopData. Its registered
// factory replaces the default instance. Restore always uses accepted checkpoint data.
//
// Supply Task.Instructions on each turn. Nil and empty slices both omit caller messages.
// Continue uses the saved prefix. Config.IncludeOutputInstructions appends the current
// output's nonempty guidance once after that selection. Changes can reduce provider cache reuse.
// No cache hit is guaranteed.
// Unexpected failures return zero T, nil result, and an error. Fix the cause, restore the accepted
// state, and Continue an admitted task instead of submitting that task again.
func (runner *Runner[T]) NewTurn(
	execCtx *gent.ExecutionContext, task *gent.Task,
) (T, *gent.ExecutionResult, error) {
	return runner.worker.NewTurn(execCtx, task)
}

// Continue executes the unfinished accepted turn with its saved input, turn counters, and current
// usable configuration. Required recovery runs before Loop.Next. NoActiveTurn means no unfinished
// turn exists. A clean Stop or limit pause keeps the handle reusable. An unexpected failure needs
// restoration. Live/accepted subscribers and mutable Hooks follow the same path as NewTurn.
//
// A Hook, Loop, request or output processing failure ends the attempt with zero T, a nil
// result and a wrapped error. Gent never saves a terminal outcome for that failure. Repair
// the cause and restore the accepted head before continuing. A handled tool error can
// instead supply safe feedback to the model. Keep the private cause out of that feedback.
func (runner *Runner[T]) Continue(
	execCtx *gent.ExecutionContext,
) (
	T,
	*gent.ExecutionResult,
	error,
) {
	return runner.worker.Continue(execCtx)
}

// GetLastTurnResult reads the last accepted completed result without executing or publishing it.
// A nil result means no completed turn exists. The result and all reachable values are read-only.
// Current unfinished work can coexist with this prior completed result.
func (runner *Runner[T]) GetLastTurnResult(
	execCtx *gent.ExecutionContext,
) (T, *gent.ExecutionResult, error) {
	return runner.worker.GetLastTurnResult(execCtx)
}
