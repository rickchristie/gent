package executor

import (
	"context"
	"errors"

	"github.com/rickchristie/gent"
)

// RecordedRunner runs a worker whose caller reads the accepted answer from storage.
// Run admits a new task. Resume continues accepted work without resubmitting the task.
type RecordedRunner interface {
	Run(ctx context.Context, name string, task *gent.Task) (*gent.ExecutionResult, error)
	Resume(ctx context.Context, state *gent.RunState) (*gent.ExecutionResult, error)
}

// Recorded uses this runner's loop, output checks and lifecycle. Both operations require a
// Recorder. A missing Recorder fails before admission or transfer of the saved state.
func (runner *Runner[T]) Recorded() RecordedRunner {
	return recordedRunner[T]{runner}
}

type recordedRunner[T any] struct{ runner *Runner[T] }

var errRecorderRequired = errors.New("gent: recorded execution requires Config.Recorder")

func (r recordedRunner[T]) Run(
	ctx context.Context, name string, task *gent.Task,
) (*gent.ExecutionResult, error) {
	if !r.runner.worker.HasRecorder() {
		return nil, errRecorderRequired
	}
	_, result, err := r.runner.Run(ctx, name, task)
	return result, err
}

func (r recordedRunner[T]) Resume(
	ctx context.Context, state *gent.RunState,
) (*gent.ExecutionResult, error) {
	if !r.runner.worker.HasRecorder() {
		return nil, errRecorderRequired
	}
	_, result, err := r.runner.Resume(ctx, state)
	return result, err
}
