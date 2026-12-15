package genttest

import (
	"context"
	"fmt"
	"sync"
)

// Point selects a one-based occurrence after a control is installed. By default it counts
// all runs of this harness. Use ForRun to synchronize a particular conversation.
type Point struct {
	stage string
	n     int
	run   string
	route route
}

// BeforeNewTurn is reached before the real Runner admits the task.
func BeforeNewTurn(n int) Point { return Point{stage: "new turn", n: n} }

// BeforeModelCall is reached during preparation of a scripted model request.
func BeforeModelCall(n int) Point { return Point{stage: "model call", n: n} }

// BeforeSave is reached before the application's Recorder.Save receives the batch.
func BeforeSave(n int) Point { return Point{stage: "save", n: n} }

// AfterCommit is reached only after the application's Recorder.Save returns nil.
func AfterCommit(n int) Point { return Point{stage: "commit", n: n} }

// ForRun counts occurrences with the given Gent run ID.
func (p Point) ForRun(id string) Point { p.run = id; return p }

// Control installs a single action for a matching call.
type Control struct {
	h *Harness
	p Point
}

// At selects an operation on this harness. Install the control before starting the worker.
func (h *Harness) At(p Point) Control {
	if p.stage == "" || p.n < 1 {
		panic("genttest: a control needs an operation and a positive occurrence")
	}
	return Control{h, p}
}

type action struct {
	point Point
	count int
	run   func(context.Context) error
}

func (c Control) install(f func(context.Context) error) {
	c.h.mu.Lock()
	defer c.h.mu.Unlock()
	c.h.actions = append(c.h.actions, &action{point: c.p, run: f})
}

// FailOnce returns err to the worker when the selected operation is reached.
func (c Control) FailOnce(err error) {
	if err == nil {
		panic("genttest: FailOnce requires a non-nil error")
	}
	c.install(func(context.Context) error { return err })
}

// Gate lets the test wait until the worker arrives, then release it at a known point.
type Gate struct {
	point   Point
	reached chan struct{}
	release chan struct{}
	once    sync.Once
}

// Hold blocks the matching worker until Release, worker cancellation, or test cleanup.
func (c Control) Hold() *Gate {
	g := &Gate{point: c.p, reached: make(chan struct{}), release: make(chan struct{})}
	c.h.t.Cleanup(g.Release)
	c.install(func(ctx context.Context) error {
		close(g.reached)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-g.release:
			return nil
		}
	})
	return g
}

// Wait returns once the worker has reached the gate. Supply a context with a test deadline.
func (g *Gate) Wait(ctx context.Context) error {
	select {
	case <-g.reached:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("genttest: waiting for %s %d: %w", g.point.stage, g.point.n, ctx.Err())
	}
}

// Release allows the worker to proceed. Repeated calls are safe.
func (g *Gate) Release() { g.once.Do(func() { close(g.release) }) }

func (h *Harness) visit(ctx context.Context, stage Point, run string) error {
	h.mu.Lock()
	var matched []func(context.Context) error
	for _, a := range h.actions {
		if a.point.stage != stage.stage || a.point.run != "" && a.point.run != run {
			continue
		}
		if a.point.route.model != "" && a.point.route.model != stage.route.model {
			continue
		}
		if a.point.route.call != "" && a.point.route.call != stage.route.call {
			continue
		}
		if a.count < a.point.n {
			a.count++
			if a.count == a.point.n {
				matched = append(matched, a.run)
			}
		}
	}
	h.mu.Unlock()
	for _, f := range matched {
		if err := f(ctx); err != nil {
			return err
		}
	}
	return nil
}
