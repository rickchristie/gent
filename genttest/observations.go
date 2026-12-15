package genttest

import (
	"fmt"
	"slices"
	"testing"

	"github.com/rickchristie/gent"
)

// AssertOperations compares the complete sequence of worker operations.
func (h *Harness) AssertOperations(t testing.TB, want ...Operation) {
	t.Helper()
	var got []Operation
	for _, call := range h.Calls() {
		got = append(got, call.Operation)
	}
	checkSequence(t, "operations", got, want)
}

// AssertRestoreCursor checks the cursor of the most recent Restore attempt.
func (h *Harness) AssertRestoreCursor(t testing.TB, want int) {
	t.Helper()
	calls := h.Calls()
	for i := len(calls) - 1; i >= 0; i-- {
		if calls[i].Operation == RestoreCall {
			if got := calls[i].Cursor; got != want {
				t.Errorf("genttest: restored cursor %d, want %d", got, want)
			}
			return
		}
	}
	t.Errorf("genttest: no Restore, want cursor %d", want)
}

// ModelRequests returns the read-only requests that reached the scripted adapter, after
// preparation, hooks and attachment resolution. Replayed responses add no requests.
func (h *Harness) ModelRequests(id string) []*gent.ModelCallRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	var requests []*gent.ModelCallRequest
	for _, r := range h.requests {
		if r.model == id {
			requests = append(requests, r.request)
		}
	}
	return requests
}

// AssertModelCalls counts actual provider attempts, including scripted provider errors.
func (h *Harness) AssertModelCalls(t testing.TB, id string, want int) {
	t.Helper()
	if got := len(h.ModelRequests(id)); got != want {
		t.Errorf("genttest: model %q received %d calls, want %d", id, got, want)
	}
}

// AssertModelCallOrder compares the roles in provider dispatch order.
func (h *Harness) AssertModelCallOrder(t testing.TB, want ...string) {
	t.Helper()
	h.mu.Lock()
	var got []string
	for _, r := range h.requests {
		got = append(got, r.model)
	}
	h.mu.Unlock()
	checkSequence(t, "model calls", got, want)
}

// AssertAllResponsesUsed checks that every sequence reached its end at least once.
// It is optional so a test can leave fallback responses unused.
func (h *Harness) AssertAllResponsesUsed(t testing.TB) {
	t.Helper()
	h.mu.Lock()
	var unused []string
	for key, script := range h.scripts {
		if n := len(script) - h.used[key]; n > 0 {
			unused = append(unused, fmt.Sprintf("model %q call %q: %d", key.model, key.call, n))
		}
	}
	h.mu.Unlock()
	slices.Sort(unused)
	if len(unused) != 0 {
		t.Errorf("genttest: unused responses %v", unused)
	}
}

// ToolCalls returns completed tool operations in observation order. Arguments contains
// the original JSON. The matching reply carries the actual application result.
func (h *Harness) ToolCalls() []ToolCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	var calls []ToolCall
	for _, tool := range h.tools {
		calls = append(calls, ToolCall{Name: tool.Name(), Arguments: tool.RawArguments()})
	}
	return calls
}

// ToolReplies returns the read-only replies prepared by the application tool chain.
func (h *Harness) ToolReplies() []*gent.ModelToolCallResponse {
	h.mu.Lock()
	defer h.mu.Unlock()
	var replies []*gent.ModelToolCallResponse
	for _, tool := range h.tools {
		replies = append(replies, tool.Response())
	}
	return replies
}

// AssertToolCalls compares completed tool names in observation order.
func (h *Harness) AssertToolCalls(t testing.TB, want ...string) {
	t.Helper()
	var got []string
	for _, call := range h.ToolCalls() {
		got = append(got, call.Name)
	}
	checkSequence(t, "tool calls", got, want)
}

func checkSequence[T comparable](t testing.TB, name string, got, want []T) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("genttest: %s %v, want %v", name, got, want)
	}
}
