package gent

import (
	"context"
	"fmt"
)

// RunOnce owns a new conversation for the duration of one NewTurn call.
func RunOnce[T any](
	ctx context.Context, runner *Runner[T], name string, task *Task,
) (T, *ExecutionResult, error) {
	var initial LoopData
	var err error
	if task != nil && task.InitialLoopData != nil {
		initial, err = runner.config.Codecs.initialData(task.InitialLoopData)
		if err != nil {
			var zero T
			return zero, nil, err
		}
	}
	execCtx, err := runner.newExecutionContext(ctx, name, initial)
	if err != nil {
		var zero T
		return zero, nil, err
	}
	defer execCtx.Release()
	return runner.newTurn(execCtx, task, initial)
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
