package gent

import (
	"context"
	"fmt"
)

// RunOnce owns a new conversation for the duration of one NewTurn call.
func RunOnce[T any](
	ctx context.Context, runner *Runner[T], name string, task *Task,
) (T, *ExecutionResult, error) {
	execCtx, err := runner.NewExecutionContext(ctx, name)
	if err != nil {
		var zero T
		return zero, nil, err
	}
	defer execCtx.Release()
	return runner.NewTurn(execCtx, task)
}

// ResumeOnce owns the handle only after Restore succeeds. Continue decides whether the
// accepted turn needs work. A failed restore has no execution result to return.
func ResumeOnce[T any](
	ctx context.Context, runner *Runner[T], state *RunState,
) (T, *ExecutionResult, error) {
	var zero T
	restored, err := runner.Restore(ctx, state)
	if err != nil {
		return zero, nil, err
	}
	if restored.Status != RestoreReady {
		cause := ErrInvalidArchive
		if restored.Status == RestoreIncompatible {
			cause = ErrIncompatibleCheckpoint
		}
		return zero, nil, fmt.Errorf("gent: resume run %q at event %d: restore %s: %w: %s",
			state.RunId(), state.LastAppliedEventSequenceNumber(), restored.Status, cause,
			restored.Detail)
	}
	defer restored.Context.Release()
	return runner.Continue(restored.Context)
}
