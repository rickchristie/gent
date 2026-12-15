package executor_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Observe the handle through the same configuration hook a custom loop can use.
type workerLoop struct {
	processor gent.Output[json.RawMessage]
	configure error
	execCtx   *gent.ExecutionContext
	next      func(*gent.ExecutionContext) (*gent.AgentLoopResult, error)
}

func (loop *workerLoop) ConfigureExecution(execCtx *gent.ExecutionContext) error {
	loop.execCtx = execCtx
	return loop.configure
}

func (loop *workerLoop) Output() gent.Output[json.RawMessage] { return loop.processor }

func (loop *workerLoop) Next(execCtx *gent.ExecutionContext) (*gent.AgentLoopResult, error) {
	return loop.next(execCtx)
}

func newWorkerLoop(t *testing.T) *workerLoop {
	t.Helper()
	processor, err := output.NewSchemaOutputFromJSON[json.RawMessage](json.RawMessage(
		`{"type":"object","properties":{"approved":{"type":"boolean"}},"required":["approved"]}`))
	require.NoError(t, err)
	return &workerLoop{processor: processor}
}

func assertWorkerReleased(t *testing.T, runner *executor.Runner[json.RawMessage],
	execCtx *gent.ExecutionContext,
) {
	t.Helper()
	require.NotNil(t, execCtx)
	value, result, err := runner.Continue(execCtx)
	assert.EqualError(t, err, fmt.Sprintf(
		"gent: run %q needs accepted-state restoration before execution", execCtx.RunId()))
	assert.Nil(t, value)
	assert.Nil(t, result)
}

func TestWorkerRunAndResume(t *testing.T) {
	type input struct{ pause bool }
	type expected struct {
		value json.RawMessage
		calls int
		err   error
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	const answer = `{"approved":true}`
	for _, tc := range []testCase{
		{"finished", input{}, expected{json.RawMessage(answer), 1, nil}},
		{"paused", input{true}, expected{json.RawMessage(answer), 2, nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			store := &executionRecorder{codecs: gent.NewCodecRegistry()}
			config := &gent.Config{Recorder: store, Codecs: store.codecs}
			task := gent.NewTask(gent.TextPart("Decide."))
			task.Instructions = []*gent.ModelMessage{gent.TextParts(gent.ChatMessageTypeSystem, "Rule")}
			calls := 0
			next := func(execCtx *gent.ExecutionContext) (*gent.AgentLoopResult, error) {
				calls++
				assert.Equal(t, "job-1", execCtx.Name())
				got, err := execCtx.Task()
				require.NoError(t, err)
				assert.Equal(t, task, got)
				assert.Equal(t, task.Instructions, execCtx.Instructions())
				if tc.in.pause && calls == 1 {
					execCtx.Stop()
					return &gent.AgentLoopResult{Action: gent.LAContinue}, nil
				}
				return gent.AcceptOutput(execCtx, &gent.OutputResult[json.RawMessage]{
					Accepted: true, Value: json.RawMessage(answer),
					Content: []gent.ContentPart{gent.TextPart(answer)},
				}, nil)
			}
			loop := newWorkerLoop(t)
			loop.next = next
			first := executor.NewRunner(loop, config)
			value, result, err := first.Run(ctx, "job-1", task)
			require.NoError(t, err)
			turn := loop.execCtx.TurnId()
			assertWorkerReleased(t, first, loop.execCtx)

			fresh := newWorkerLoop(t)
			fresh.next = next
			replacement := executor.NewRunner(fresh, config)
			if tc.in.pause {
				assert.Nil(t, value)
				assert.Equal(t, &gent.ExecutionResult{Status: gent.ExecutionPaused, TurnId: turn,
					TerminationReason: gent.TerminationStopped}, result)
				value, result, err = replacement.Resume(ctx, store.latest(t, store.codecs))
				require.ErrorIs(t, err, tc.want.err)
				assertWorkerReleased(t, replacement, fresh.execCtx)
			}
			assert.Equal(t, tc.want.value, value)
			assert.Equal(t, &gent.ExecutionResult{Status: gent.ExecutionFinished, TurnId: turn,
				TerminationReason: gent.TerminationSuccess,
				Output:            []gent.ContentPart{gent.TextPart(answer)}}, result)
			assert.Equal(t, result, store.view.Checkpoint.Outcome.Result)

			// A retry after terminal acceptance must not repeat work or return the old answer.
			count := len(store.batches)
			value, result, err = replacement.Resume(ctx, store.latest(t, store.codecs))
			require.NoError(t, err)
			assert.Nil(t, value)
			assert.Equal(t, &gent.ExecutionResult{Status: gent.ExecutionNoActiveTurn}, result)
			assertWorkerReleased(t, replacement, fresh.execCtx)
			assert.Len(t, store.batches, count)
			assert.Equal(t, tc.want.calls, calls)
		})
	}
}

func TestWorkerResumeRejectsUnusableState(t *testing.T) {
	store := &executionRecorder{codecs: gent.NewCodecRegistry()}
	config := &gent.Config{Recorder: store, Codecs: store.codecs}
	original := executor.NewRunner(&resumeLoop{}, config)
	_, _, err := original.Run(t.Context(), "original", gent.NewTask(gent.TextPart("Check.")))
	require.NoError(t, err)
	count := len(store.batches)
	type input struct{ state *gent.RunState }
	type expected struct {
		cause  error
		status gent.RestoreStatus
		detail string
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []testCase{
		{"no admission", input{gent.NewRunState("empty")}, expected{gent.ErrInvalidArchive,
			gent.RestoreInvalid, "gent: execution needs one accepted root checkpoint and runtime"}},
		{"missing loop", input{store.latest(t, store.codecs)}, expected{gent.ErrIncompatibleCheckpoint,
			gent.RestoreIncompatible, `gent: missing or incompatible saved component "loop"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, err := store.codecs.MarshalRunState(tc.in.state)
			require.NoError(t, err)
			loop := newWorkerLoop(t)
			runner := executor.NewRunner(loop, config)
			value, result, err := runner.Resume(t.Context(), tc.in.state)
			assert.Nil(t, value)
			assert.Nil(t, result)
			assert.ErrorIs(t, err, tc.want.cause)
			assert.EqualError(t, err, fmt.Sprintf("gent: resume run %q at event %d: restore %s: %s: %s",
				tc.in.state.RunId(), tc.in.state.LastAppliedEventSequenceNumber(), tc.want.status,
				tc.want.cause, tc.want.detail))
			if loop.execCtx != nil {
				assertWorkerReleased(t, runner, loop.execCtx)
			}
			after, err := store.codecs.MarshalRunState(tc.in.state)
			require.NoError(t, err)
			assert.Equal(t, before, after)
			assert.Len(t, store.batches, count)
		})
	}
}

func TestWorkerFailuresReleaseContext(t *testing.T) {
	store := &executionRecorder{codecs: gent.NewCodecRegistry()}
	config := &gent.Config{Recorder: store, Codecs: store.codecs}
	task := gent.NewTask(gent.TextPart("Decide."))
	pause := newWorkerLoop(t)
	pause.next = func(execCtx *gent.ExecutionContext) (*gent.AgentLoopResult, error) {
		execCtx.Stop()
		return &gent.AgentLoopResult{Action: gent.LAContinue}, nil
	}
	_, result, err := executor.NewRunner(pause, config).Run(t.Context(), "job", task)
	require.NoError(t, err)
	require.Equal(t, gent.ExecutionPaused, result.Status)
	snapshot := store.runStateSnapshots[len(store.runStateSnapshots)-1]
	failure := errors.New("service unavailable")
	type input struct{ resume, cancel, setup bool }
	type expected struct {
		cause error
		calls int
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []testCase{
		{"create", input{setup: true}, expected{failure, 0}},
		{"restore", input{resume: true, setup: true}, expected{failure, 0}},
		{"canceled run", input{cancel: true}, expected{context.Canceled, 0}},
		{"canceled resume", input{resume: true, cancel: true}, expected{context.Canceled, 0}},
		{"new turn", input{}, expected{failure, 1}},
		{"continue", input{resume: true}, expected{failure, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.in.cancel {
				cancel()
			}
			loop := newWorkerLoop(t)
			calls := 0
			loop.next = func(*gent.ExecutionContext) (*gent.AgentLoopResult, error) {
				calls++
				return nil, failure
			}
			if tc.in.setup {
				loop.configure = failure
			}
			runner := executor.NewRunner(loop, &gent.Config{Codecs: store.codecs})
			var value json.RawMessage
			var result *gent.ExecutionResult
			var err error
			if tc.in.resume {
				loaded, loadErr := store.codecs.UnmarshalRunState(snapshot)
				require.NoError(t, loadErr)
				require.Equal(t, gent.RunStateReady, loaded.Status)
				value, result, err = runner.Resume(ctx, loaded.State)
			} else {
				value, result, err = runner.Run(ctx, "job", task)
			}
			assert.ErrorIs(t, err, tc.want.cause)
			assert.Nil(t, value)
			assert.Nil(t, result)
			assert.Equal(t, tc.want.calls, calls)
			assertWorkerReleased(t, runner, loop.execCtx)
		})
	}
}
