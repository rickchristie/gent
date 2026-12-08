package genttest

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/executor"
)

// Harness shares a read-only script, lifecycle observations and one-shot controls between workers.
type Harness struct {
	t      testing.TB
	script Script
	Files  *MemoryAttachmentStore

	mu      sync.Mutex
	calls   []Call
	actions []*action
}

// NewHarness prepares a local script. The empty script answers "OK". A replacement worker can
// use a new harness with the same script because accepted progress belongs to the saved turn.
func NewHarness(t testing.TB, steps Script) *Harness {
	t.Helper()
	if len(steps) == 0 {
		steps = Script{Answer{Text: "OK"}}
	}
	h := &Harness{t: t, script: make(Script, len(steps)), Files: NewAttachmentStore()}
	for i, step := range steps {
		if step == nil {
			t.Fatalf("genttest: script step %d is nil", i)
		}
		h.script[i] = step.scriptStep()
	}
	return h
}

// Operation identifies the lifecycle call made by the application.
type Operation string

const (
	// NewTurnCall records submitted input before admission, including unsuccessful attempts.
	NewTurnCall Operation = "new_turn"
	// RestoreCall records the run and accepted cursor supplied to Restore.
	RestoreCall Operation = "restore"
	// ContinueCall records an attempt to resume an existing turn.
	ContinueCall Operation = "continue"
)

// Call records what the application supplied. A successful Restore also records the task and
// effective instructions from the restored context. CaptureError reports an observation failure
// independently of the operation. Nested values are read-only.
type Call struct {
	Operation    Operation
	RunId        string
	Cursor       uint64
	Task         *gent.Task
	Instructions []*gent.ModelMessage
	CaptureError error
}

// Calls returns observations in invocation order, including calls currently in progress.
func (h *Harness) Calls() []Call {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.calls)
}

func (h *Harness) observe(call Call) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, call)
	return len(h.calls) - 1
}

// Runner exposes the real string Runner lifecycle with observations and test controls.
type Runner struct {
	*executor.Runner[string]
	h *Harness
}

// Runner builds a new worker. The caller's recorder, codecs, hooks, limits, and subscribers run
// normally. If omitted, the attachment store and local tool handlers come from this harness.
func (h *Harness) Runner(config *gent.Config) *Runner { return h.runner(config, nil) }

func (h *Harness) runner(config *gent.Config,
	pad func(*gent.ExecutionContext, Step) error,
) *Runner {
	cfg := *config
	if cfg.AttachmentStore == nil {
		cfg.AttachmentStore = h.Files
	}
	if cfg.Recorder != nil {
		cfg.Recorder = h.WrapRecorder(cfg.Recorder)
	}
	if cfg.ToolChain == nil {
		cfg.ToolChain = h.toolChain()
	}
	return &Runner{executor.NewRunner[string](newLoop(h, pad), &cfg), h}
}

func captureCall(call *Call, codecs *gent.CodecRegistry, task *gent.Task,
	instructions []*gent.ModelMessage,
) {
	if task != nil {
		copy, err := codecs.Clone(task)
		if err != nil {
			call.CaptureError = err
			return
		}
		call.Task = copy.(*gent.Task)
	}
	copy, err := codecs.Clone(instructions)
	if err != nil {
		call.CaptureError = err
		return
	}
	call.Instructions = copy.([]*gent.ModelMessage)
}

// NewTurn records the caller's submitted task and effective prefix before delegating to Gent.
func (r *Runner) NewTurn(execCtx *gent.ExecutionContext, task *gent.Task) (
	string, *gent.ExecutionResult, error,
) {
	call := Call{Operation: NewTurnCall, RunId: execCtx.RunId()}
	instructions := execCtx.Instructions()
	if task != nil && task.Instructions != nil {
		instructions = task.Instructions
	}
	captureCall(&call, execCtx.Codecs(), task, instructions)
	r.h.observe(call)
	if err := r.h.visit(execCtx.Context(), BeforeNewTurn(1), call.RunId); err != nil {
		return "", nil, err
	}
	return r.Runner.NewTurn(execCtx, task)
}

// Restore observes the cursor supplied by storage and delegates ownership to Gent.
func (r *Runner) Restore(ctx context.Context, state *gent.RunState) (*gent.RestoreResult, error) {
	call := Call{Operation: RestoreCall, RunId: state.RunId(),
		Cursor: state.LastAppliedEventSequenceNumber()}
	i := r.h.observe(call)
	result, err := r.Runner.Restore(ctx, state)
	if err == nil && result.Status == gent.RestoreReady {
		execCtx := result.Context
		task, readErr := execCtx.Task()
		if readErr == nil {
			captureCall(&call, execCtx.Codecs(), task, execCtx.Instructions())
		} else {
			call.CaptureError = readErr
		}
		r.h.mu.Lock()
		r.h.calls[i] = call
		r.h.mu.Unlock()
	}
	return result, err
}

// Continue retains Gent's busy, pause, no-active-turn and unexpected-error behavior.
func (r *Runner) Continue(execCtx *gent.ExecutionContext) (string, *gent.ExecutionResult, error) {
	r.h.observe(Call{Operation: ContinueCall, RunId: execCtx.RunId()})
	return r.Runner.Continue(execCtx)
}

type observedRecorder struct {
	h    *Harness
	next gent.Recorder
}

// WrapRecorder adds save controls to an application recorder used with its own loop.
func (h *Harness) WrapRecorder(next gent.Recorder) gent.Recorder {
	return observedRecorder{h, next}
}

func (r observedRecorder) Save(ctx context.Context, batch *gent.SaveBatch,
	capture func() (*gent.RunState, error),
) error {
	if err := r.h.visit(ctx, BeforeSave(1), batch.RunId); err != nil {
		return err
	}
	if err := r.next.Save(ctx, batch, capture); err != nil {
		return err
	}
	return r.h.visit(ctx, AfterCommit(1), batch.RunId)
}

func scriptError(index int, value any) error {
	return fmt.Errorf("genttest: step %d (%T) has no model response", index, value)
}
