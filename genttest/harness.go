package genttest

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/rickchristie/gent"
	core "github.com/rickchristie/gent/internal/core"
)

// Harness supplies local model responses, observations and one-shot controls. The application
// still selects the loop, recorder, tools, attachment store and all other execution policies.
type Harness struct {
	t        testing.TB
	mu       sync.Mutex
	calls    []Call
	actions  []*action
	scripts  map[route]Script
	runtime  *gent.Runtime
	used     map[route]int
	requests []modelRequest
	tools    []*gent.ToolCallRecord
}

// NewHarness optionally binds a sequential script to DefaultModelId. Each run starts from the
// first response. Later turns continue the sequence. Give a replacement worker the same full
// scripts. Only accepted checkpoints carry progress into the replacement.
func NewHarness(t testing.TB, defaults ...Script) *Harness {
	t.Helper()
	if len(defaults) > 1 {
		t.Fatalf("genttest: supply at most one default script")
	}
	h := &Harness{t: t, scripts: make(map[route]Script), used: make(map[route]int)}
	if len(defaults) == 1 {
		h.ForModel(gent.DefaultModelId).Respond(defaults[0]...)
	}
	return h
}

// Runtime seals the configured responses. It never consults a provider registry or installs
// tools. Use the same executor.NewRunner call as in production.
func (h *Harness) Runtime() *gent.Runtime {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.runtime == nil {
		h.runtime = core.NewObservedRuntime(core.RuntimeObserver{
			Model: h.resolve, NewTurn: h.newTurn, Restore: h.restore,
			Continue: func(execCtx *gent.ExecutionContext) {
				h.observe(Call{Operation: ContinueCall, RunId: execCtx.RunId()})
			},
			Recorder: func(next gent.Recorder) gent.Recorder { return observedRecorder{h, next} },
			Tool: func(record *gent.ToolCallRecord) {
				h.mu.Lock()
				defer h.mu.Unlock()
				h.tools = append(h.tools, record)
			},
		})
	}
	return h.runtime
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
	Cursor       int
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

func (h *Harness) update(i int, call Call) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls[i] = call
}

// Keep the submitted task stable even if a worker fails before admission and the caller edits it.
// Capture the effective prefix without calling Output.Instructions a second time.
func (h *Harness) newTurn(execCtx *gent.ExecutionContext, task *gent.Task) (
	func([]*gent.ModelMessage), error,
) {
	call := Call{Operation: NewTurnCall, RunId: execCtx.RunId()}
	if task != nil {
		value, err := execCtx.Codecs().Clone(task)
		call.CaptureError = err
		if err == nil {
			call.Task = value.(*gent.Task)
			call.Instructions = call.Task.Instructions
		}
	}
	index := h.observe(call)
	if err := h.visit(execCtx.Context(), BeforeNewTurn(1), call.RunId); err != nil {
		return nil, err
	}
	return func(prefix []*gent.ModelMessage) {
		call.Instructions = prefix
		h.update(index, call)
	}, nil
}

func (h *Harness) restore(state *gent.RunState) func(*gent.ExecutionContext) {
	call := Call{Operation: RestoreCall, RunId: state.RunId(),
		Cursor: state.LastAppliedEventSequenceNumber()}
	index := h.observe(call)
	return func(execCtx *gent.ExecutionContext) {
		call.Task, call.CaptureError = execCtx.Task()
		call.Instructions = execCtx.Instructions()
		// A fresh worker may only replay a completed role. Its accepted position counts
		// towards script coverage but never towards this worker's dispatch count.
		for key := range h.scripts {
			position, err := key.position(execCtx)
			if err != nil {
				call.CaptureError = errors.Join(call.CaptureError, err)
				continue
			}
			h.mu.Lock()
			h.used[key] = max(h.used[key], position)
			h.mu.Unlock()
		}
		h.update(index, call)
	}
}

type observedRecorder struct {
	h    *Harness
	next gent.Recorder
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
