package compaction_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/compaction"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/output"
	"github.com/rickchristie/gent/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type args struct {
	ID string `json:"policyId"`
}

const original = `{"policyId":"requested"}`
const write = `{"policyId":"a"}`
const noAccess = `{"policyId":"denied"}`
const body = `# Policy A

Allow the whole text for viewing.`
const get = "get_policy"
const change = "change_booking"

type summary struct {
	name, raw, effective string
	status               gent.ToolCallStatus
	recovery             gent.ToolRecoveryStatus
	text                 string
}

func project(t *testing.T, registry *gent.CodecRegistry, calls gent.ToolCalls) []summary {
	t.Helper()
	var out []summary
	for _, c := range calls {
		r := c.Record
		require.NotNil(t, r)
		assert.Equal(t, r.ToolCallID(), c.ToolCallId)
		item := summary{name: c.Name, raw: r.RawArguments(), status: c.Status,
			text: gent.ContentText(c.Result), recovery: c.RecoveryStatus}
		if r.Input() != nil {
			v, err := gent.ToolInputValue[*args](registry, c)
			require.NoError(t, err)
			item.effective = v.ID
		}
		out = append(out, item)
	}
	return out
}

type testStrategy struct {
	keep  bool
	steps []gent.ToolCalls
}

func (p *testStrategy) Compact(
	ctx context.Context, s *gent.CompactionSession,
) (*gent.CompactionPlan, error) {
	calls := s.ToolCalls(s.Work)
	p.steps = append(p.steps, calls)
	source := s.Work
	var policy gent.Messages
	if p.keep {
		// A denied read replaces the previous policy with its safe reply.
		for _, c := range calls.Named(get) {
			exchange, err := s.Exchange(c)
			if err != nil {
				return nil, err
			}
			source, err = s.Remove(source, exchange...)
			if err != nil {
				return nil, err
			}
			policy = exchange
		}
	}
	messages, err := summaryInput(s, s.InOrder(s.ActiveSummaries, s.Users, source), "Summarize.")
	if err != nil {
		return nil, err
	}
	result, err := s.Summarize(ctx, messages, &gent.SummaryOptions{ModelId: "summary"})
	if err != nil {
		return nil, err
	}
	return s.Compose(s.Users, result, s.Protected, policy)
}

type store struct {
	registry                *gent.CodecRegistry
	rows                    []gent.StoredBatch
	snapshots               []*gent.StoredSnapshot
	compacted, ready        []int
	interrupt               int
	rejectPlan, losePlanAck bool
}

var stop = errors.New("simulated lost acknowledgement")

func (s *store) Save(
	_ context.Context, b *gent.SaveBatch, capture func() (*gent.RunState, error),
) error {
	p, err := s.registry.PrepareSave(b, capture, 1)
	if err != nil {
		return err
	}
	if b.Checkpoint != nil && b.Checkpoint.Phase == gent.PhaseCompactionCompleted && s.rejectPlan {
		return stop
	}
	s.rows = append(s.rows, p.Batch)
	s.snapshots = append(s.snapshots, p.Snapshot)
	if b.Checkpoint != nil {
		switch b.Checkpoint.Phase {
		case gent.PhaseCompactionCompleted:
			s.compacted = append(s.compacted, len(s.rows))
			if s.losePlanAck {
				return stop
			}
		case gent.PhaseToolReady:
			s.ready = append(s.ready, len(s.rows))
			if s.interrupt == len(s.ready) {
				return stop
			}
		}
	}
	return nil
}

type worker struct {
	db        *store
	strategy  *testStrategy
	h         *genttest.Harness
	runner    *executor.Runner[string]
	handled   []string
	inspected int
	recovered *gent.ToolExecutionResponse
}

func newWorker(t *testing.T, keep bool, report gent.ToolRecoveryStatus) *worker {
	return withFinalRead(t, keep, report, noAccess)
}

const nextPolicy = "# Superseding policy B"

func withFinalRead(t *testing.T, keep bool, report gent.ToolRecoveryStatus, final string) *worker {
	t.Helper()
	w := &worker{db: &store{registry: gent.NewCodecRegistry()}}
	w.h = genttest.NewHarness(t, genttest.Script{
		genttest.ToolCall{Name: get, Arguments: original},
		genttest.ToolCall{Name: change, Arguments: write},
		genttest.ToolCall{Name: change, Arguments: write},
		genttest.ToolCall{Name: get, Arguments: final},
		genttest.Answer{Text: "Done."},
	})
	w.h.ForModel("summary").Respond(genttest.Answer{Text: "S1"}, genttest.Answer{Text: "S2"},
		genttest.Answer{Text: "S3"}, genttest.Answer{Text: "S4"})
	policy := gent.DefineTool(get, func(
		ctx context.Context, _ gent.LoopData, in *args,
	) (*gent.ToolExecutionResponse, error) {
		w.handled = append(w.handled, get+" "+in.ID)
		if in.ID == "another" {
			return &gent.ToolExecutionResponse{Status: gent.ToolExecuted,
				Parts: []gent.ContentPart{gent.TextPart(nextPolicy)}}, nil
		}
		if in.ID == "fail" {
			return nil, errors.New("diagnostic unavailable to model")
		}
		if in.ID == "denied" {
			return &gent.ToolExecutionResponse{Status: gent.ToolBlocked, Instructions: "No permission."}, nil
		}
		return &gent.ToolExecutionResponse{Status: gent.ToolExecuted,
			Parts: []gent.ContentPart{gent.TextPart(body)}}, nil
	}).MustBuild()
	booking := gent.DefineTool(change, func(
		ctx context.Context, _ gent.LoopData, in *args,
	) (*gent.ToolExecutionResponse, error) {
		w.handled = append(w.handled, change+" "+in.ID)
		return &gent.ToolExecutionResponse{Status: gent.ToolExecuted,
			Parts: []gent.ContentPart{gent.TextPart("Confirmed.")}}, nil
	}).Recovery(func(
		ctx context.Context, req *gent.ToolRecoveryRequest[*args],
	) (*gent.ToolRecoveryResponse, error) {
		w.inspected++
		if report == "" {
			return nil, errors.New("private recovery diagnostic")
		}
		response := &gent.ToolRecoveryResponse{Status: report, Instructions: "Checked."}
		if report == gent.ToolRecoveryCompleted {
			response.Execution = w.recovered
		}
		return response, nil
	}).MustBuild()
	chain := toolchain.New().RegisterTool(policy).RegisterTool(booking)
	require.NoError(t, chain.RegisterCodecs(w.db.registry))
	w.strategy = &testStrategy{keep: keep}
	hooks := &gent.Hooks{BeforeToolCall: func(_ context.Context, e *gent.BeforeToolCallEvent) error {
		if arg, ok := e.Args.(*args); ok && arg.ID == "requested" {
			e.Args = &args{"effective"}
		}
		return nil
	}}
	w.runner = executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
		&gent.Config{
			Runtime: w.h.Runtime(), Hooks: hooks, ToolChain: chain, Recorder: w.db, Codecs: w.db.registry,
			CompactionTrigger:  compaction.NewStatThresholdTrigger().OnCounter(gent.SCIterations, 1),
			CompactionStrategy: w.strategy,
		})
	return w
}

func load(t *testing.T, w *worker, s *store, n, start int) *gent.RunState {
	id := s.rows[0].Batch(t, s.registry).RunId
	var snapshot *gent.StoredSnapshot
	if start > 0 {
		snapshot = s.snapshots[start-1]
		require.NotNil(t, snapshot)
	}
	read := func(ctx context.Context, first, last, limit int) ([]gent.StoredBatch, error) {
		for _, r := range s.rows[start:n] {
			if r.Receipt.FirstEventSequenceNumber >= first {
				return []gent.StoredBatch{r}, nil
			}
		}
		return nil, nil
	}
	state, err := gent.LoadRunState(t.Context(), w.db.registry, read, gent.LoadRunOptions{
		RunId: id, LastEventNumber: s.rows[n-1].Receipt.LastEventSequenceNumber,
		Snapshot: snapshot, PageSize: 1})
	require.NoError(t, err)
	return state
}

func activeBodies(w *worker) [][]string {
	var out [][]string
	for _, r := range w.h.ModelRequests(gent.DefaultModelId) {
		var found []string
		for _, m := range r.Messages {
			for _, p := range m.Parts {
				if reply, ok := p.(*gent.ModelToolCallResponse); ok && reply.Name() == get {
					found = append(found, gent.ContentText(reply.Parts()))
				}
			}
		}
		out = append(out, found)
	}
	return out
}

var read = summary{get, original, "effective", gent.ToolCallExecuted, "", body}
var edited = summary{change, write, "a", gent.ToolCallExecuted, "", "Confirmed."}
var denied = summary{get, noAccess, "denied", gent.ToolCallBlocked, "", ""}

func denialMessage() string { return gent.DefaultSteeringMessages().ToolBlocked + "No permission." }

func TestPolicyExchangeAndArchive(t *testing.T) {
	type input struct{ keep bool }
	type expected struct {
		active [][]summary
		bodies [][]string
	}
	type row struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []row{
		{"ordinary", input{},
			expected{[][]summary{{read}, {edited}, {edited}, {denied}},
				[][]string{nil, nil, nil, nil, nil}}},
		{"keep", input{true},
			expected{[][]summary{{read}, {read, edited}, {read, edited}, {read, denied}},
				[][]string{nil, {body}, {body}, {body}, {denialMessage()}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorker(t, tc.in.keep, "")
			answer, _, err := w.runner.Run(t.Context(), "operations",
				gent.NewTask(gent.TextPart("Process.")))
			require.NoError(t, err)
			assert.Equal(t, "Done.", answer)
			w.h.AssertAllResponsesUsed(t)
			require.Len(t, w.strategy.steps, 4)
			assert.Equal(t, []string{get + " effective", change + " a", change + " a", get + " denied"},
				w.handled)
			for i, c := range w.strategy.steps {
				assert.Equal(t, tc.want.active[i], project(t, w.db.registry, c))
			}
			assert.Equal(t, tc.want.bodies, activeBodies(w))
			if tc.in.keep {
				assert.Equal(t, []int{0, 0, 0, 0}, policyInSummary(w))
			}
			id := w.db.rows[0].Batch(t, w.db.registry).RunId
			view := genttest.FromStoredBatches(t, w.db.registry, id, w.db.rows).RunView(t)
			all := view.ToolCalls()
			assert.Equal(t, []summary{read, edited, edited, denied}, project(t, w.db.registry, all))
			assert.Equal(t, []summary{edited, edited}, project(t, w.db.registry, all.Named(change)))
			assert.NotEqual(t, all[1].Record.ToolCallID(), all[2].Record.ToolCallID())
			assert.Equal(t, []summary{denied},
				project(t, w.db.registry, gent.ToolCalls{all.Named(get).Last()}))
			idx := w.db.compacted[1]
			for _, start := range []int{0, w.db.compacted[0], idx} {
				fresh := newWorker(t, tc.in.keep, "")
				state := load(t, fresh, w.db, idx, start)
				answer, _, err := fresh.runner.Resume(t.Context(), state)
				require.NoError(t, err)
				assert.Equal(t, "Done.", answer)
				fresh.h.AssertAllResponsesUsed(t)
				assert.Equal(t, []string{change + " a", get + " denied"}, fresh.handled)
				assert.Equal(t, tc.want.bodies[2:], activeBodies(fresh))
				if tc.in.keep {
					assert.Equal(t, []int{0, 0}, policyInSummary(fresh))
				}
				require.Len(t, fresh.strategy.steps, 2)
				for i, c := range fresh.strategy.steps {
					assert.Equal(t, tc.want.active[i+2], project(t, fresh.db.registry, c))
				}
			}
		})
	}
}

func TestToolCallRecoveryInspection(t *testing.T) {
	type input struct {
		report   gent.ToolRecoveryStatus
		response *gent.ToolExecutionResponse
	}
	type expected struct{ outcome summary }
	type row struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []row{
		{"completed", input{gent.ToolRecoveryCompleted, &gent.ToolExecutionResponse{
			Status: gent.ToolExecuted,
			Parts:  []gent.ContentPart{gent.TextPart("Original receipt.")}}},
			expected{summary{change, write, "a", gent.ToolCallExecuted,
				gent.ToolRecoveryCompleted,
				"Original receipt."}}},
		{"completed blocked", input{gent.ToolRecoveryCompleted, &gent.ToolExecutionResponse{
			Status: gent.ToolBlocked, Instructions: "Access denied."}},
			expected{summary{change, write, "a", gent.ToolCallBlocked,
				gent.ToolRecoveryCompleted,
				""}}},
		{"completed declined", input{gent.ToolRecoveryCompleted, &gent.ToolExecutionResponse{
			Status: gent.ToolExecuted,
			Parts:  []gent.ContentPart{gent.TextPart("No vacancies. Booking unchanged.")}}},
			expected{summary{change, write, "a", gent.ToolCallExecuted,
				gent.ToolRecoveryCompleted,
				"No vacancies. Booking unchanged."}}},
		{"check failed", input{}, expected{summary{change, write, "a",
			gent.ToolCallRecoveryFailed, "", ""}}},
		{"unresolved", input{gent.ToolRecoveryUnresolved, nil},
			expected{summary{change, write, "a", gent.ToolCallUnresolved,
				gent.ToolRecoveryUnresolved, ""}}},
		{"not started", input{gent.ToolRecoveryNotStarted, nil},
			expected{summary{change, write, "a", gent.ToolCallNotStarted,
				gent.ToolRecoveryNotStarted, ""}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorker(t, true, "")
			w.db.interrupt = 2
			_, _, err := w.runner.Run(t.Context(), "operations", gent.NewTask(gent.TextPart("Process.")))
			require.ErrorIs(t, err, stop)
			assert.Equal(t, []string{get + " effective"}, w.handled)
			id := w.db.rows[0].Batch(t, w.db.registry).RunId
			view := genttest.FromStoredBatches(t, w.db.registry, id, w.db.rows).RunView(t)
			calls := view.ToolCalls()
			require.Len(t, calls, 2)
			done, pending := calls[:1], calls[1:]
			assert.Equal(t, &gent.ToolCall{ToolCallId: pending[0].ToolCallId, Name: change,
				Status: gent.ToolCallPending}, pending[0])
			assert.Same(t, pending[0], calls.Last())
			assert.Same(t, done[0], calls.LastExecuted())
			assert.Nil(t, pending.LastExecuted())
			input, err := gent.ToolInputValue[*args](w.db.registry, pending.Last())
			assert.Nil(t, input)
			assert.EqualError(t, err, fmt.Sprintf(
				"gent: tool %q call %q has no accepted input", change, pending.Last().ToolCallId))
			assert.Equal(t, []summary{read}, project(t, w.db.registry, done))
			require.Len(t, pending, 1)
			fresh := newWorker(t, true, tc.in.report)
			fresh.recovered = tc.in.response
			state := load(t, fresh, w.db, len(w.db.rows), len(w.db.rows))
			answer, _, err := fresh.runner.Resume(t.Context(), state)
			require.NoError(t, err)
			assert.Equal(t, "Done.", answer)
			assert.Equal(t, 1, fresh.inspected)
			assert.Equal(t, []string{change + " a", get + " denied"}, fresh.handled)
			rows := slices.Concat(w.db.rows, fresh.db.rows)
			final := genttest.FromStoredBatches(t, fresh.db.registry, id, rows).RunView(t)
			all := final.ToolCalls()
			assert.Equal(t, []summary{read, tc.want.outcome, edited, denied},
				project(t, fresh.db.registry, all))
			firstWrite := all[:2].Named(change)
			require.Len(t, firstWrite, 1)
			if tc.want.outcome.status == gent.ToolCallExecuted {
				require.NotNil(t, firstWrite.LastExecuted())
				assert.Equal(t, pending[0].ToolCallId, firstWrite.LastExecuted().Record.ToolCallID())
				assert.Equal(t, []summary{tc.want.outcome},
					project(t, fresh.db.registry, gent.ToolCalls{firstWrite.LastExecuted()}))
			} else {
				assert.Nil(t, firstWrite.LastExecuted())
			}
			assert.Equal(t, pending[0].ToolCallId, all[1].Record.ToolCallID())
		})
	}
}

func policyInSummary(w *worker) []int {
	var counts []int
	for _, r := range w.h.ModelRequests("summary") {
		count := 0
		for _, m := range r.Messages {
			count += strings.Count(gent.ContentText(m.Parts), body)
		}
		counts = append(counts, count)
	}
	return counts
}

func TestRejectedReadHasNoEffectiveInput(t *testing.T) {
	const invalid = `{"policyId":7}`
	w := withFinalRead(t, true, "", invalid)
	answer, _, err := w.runner.Run(t.Context(), "validate", gent.NewTask(gent.TextPart("Read.")))
	require.NoError(t, err)
	assert.Equal(t, "Done.", answer)
	w.h.AssertAllResponsesUsed(t)
	assert.Equal(t, []string{get + " effective", change + " a", change + " a"}, w.handled)
	id := w.db.rows[0].Batch(t, w.db.registry).RunId
	view := genttest.FromStoredBatches(t, w.db.registry, id, w.db.rows).RunView(t)
	active := w.strategy.steps[len(w.strategy.steps)-1].Named(get)
	for _, reads := range []gent.ToolCalls{active, view.ToolCalls().Named(get)} {
		require.Len(t, reads, 2)
		assert.Equal(t, []summary{read, {name: get, raw: invalid, status: gent.ToolCallInvalidArguments}},
			project(t, w.db.registry, reads))
		assert.Same(t, reads[0], reads.LastExecuted())
		attempt := reads.Last()
		assert.Nil(t, attempt.Result)
		input, err := gent.ToolInputValue[*args](w.db.registry, attempt)
		assert.Nil(t, input)
		assert.EqualError(t, err, fmt.Sprintf(
			"gent: tool %q call %q has no accepted input", get, attempt.ToolCallId))
	}
}

func TestSupersedingRead(t *testing.T) {
	const replacement = `{"policyId":"another"}`
	type input struct{ raw string }
	type expected struct {
		current      []string
		kind         gent.ToolResponseKind
		lastExecuted string
	}
	type row struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []row{
		{"unchanged", input{original}, expected{[]string{body}, gent.ToolResponseExecution, original}},
		{"replace", input{replacement},
			expected{[]string{nextPolicy}, gent.ToolResponseExecution, replacement}},
		{"denied", input{noAccess},
			expected{[]string{denialMessage()}, gent.ToolResponseExecution, original}},
		{"failure", input{`{"policyId":"fail"}`},
			expected{[]string{gent.DefaultSteeringMessages().ToolError},
				gent.ToolResponseCallError, original}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := withFinalRead(t, true, "", tc.in.raw)
			answer, _, err := w.runner.Run(t.Context(), "double", gent.NewTask(gent.TextPart("Process.")))
			require.NoError(t, err)
			assert.Equal(t, "Done.", answer)
			w.h.AssertAllResponsesUsed(t)
			assert.Equal(t, [][]string{nil, {body}, {body}, {body}, tc.want.current}, activeBodies(w))
			assert.Equal(t, []int{0, 0, 0, 0}, policyInSummary(w))
			id := w.db.rows[0].Batch(t, w.db.registry).RunId
			view := genttest.FromStoredBatches(t, w.db.registry, id, w.db.rows).RunView(t)
			all := view.ToolCalls()
			reads := all.Named(get)
			require.Len(t, reads, 2)
			assert.Equal(t, tc.in.raw, reads.Last().Record.RawArguments())
			assert.Equal(t, tc.want.kind, reads.Last().Record.Kind())
			require.NotNil(t, reads.LastExecuted())
			assert.Equal(t, tc.want.lastExecuted, reads.LastExecuted().Record.RawArguments())
		})
	}
}

func TestNamedToolQueries(t *testing.T) {
	w := newWorker(t, false, "")
	answer, _, err := w.runner.Run(t.Context(), "operations", gent.NewTask(gent.TextPart("Process.")))
	require.NoError(t, err)
	assert.Equal(t, "Done.", answer)
	w.h.AssertAllResponsesUsed(t)
	id := w.db.rows[0].Batch(t, w.db.registry).RunId
	view := genttest.FromStoredBatches(t, w.db.registry, id, w.db.rows).RunView(t)
	all := view.ToolCalls()
	require.Len(t, all, 4)
	type input struct{ writeTools []string }
	type expected struct {
		indices        []int
		last, executed int
	}
	type row struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []row{
		{"empty", input{}, expected{nil, -1, -1}},
		{"unknown", input{[]string{"CHANGE_BOOKING", "old"}}, expected{nil, -1, -1}},
		{"repeated", input{[]string{change, change, "cancel"}}, expected{[]int{1, 2}, 2, 2}},
		{"reversed", input{[]string{change, get}}, expected{[]int{0, 1, 2, 3}, 3, 2}},
		{"denied", input{[]string{get}}, expected{[]int{0, 3}, 3, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var want gent.ToolCalls
			for _, i := range tc.want.indices {
				want = append(want, all[i])
			}
			lookup := func(i int) *gent.ToolCall {
				if i < 0 {
					return nil
				}
				return all[i]
			}
			found := all.Named(tc.in.writeTools...)
			assert.Equal(t, want, found)
			assert.Equal(t, lookup(tc.want.last), found.Last())
			assert.Equal(t, lookup(tc.want.executed), found.LastExecuted())
			if len(found) > 0 {
				found[0] = nil
			}
			assert.Equal(t, []summary{read, edited, edited, denied}, project(t, w.db.registry, all))
		})
	}
	assert.Nil(t, all[3:].Named(get).LastExecuted())
}

func TestInspectionAcrossDispatchers(t *testing.T) {
	type input struct{ call genttest.ToolCall }
	type expected struct {
		names, answers []string
		isolated       bool
	}
	type row struct {
		name string
		in   input
		want expected
	}
	script, err := json.Marshal(map[string]string{"code": `tool.parallelCall([
    {tool:"read",args:{policyId:"a"}},
    {tool:"read",args:{policyId:"b"}}
]);`})
	require.NoError(t, err)
	for _, tc := range []row{
		{"program", input{genttest.ToolCall{Name: "run_code", Arguments: string(script)}},
			expected{[]string{"run_code", "read", "read"}, []string{"a", "b"}, false}},
		{"shared", input{genttest.ToolCall{Name: "execute_tool",
			Arguments: `{"tool":"read","args":{"policyId":"a"}}`}},
			expected{[]string{"read"}, []string{"a"}, true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool := gent.DefineTool("read", func(ctx context.Context, d gent.LoopData, input *args) (
				*gent.ToolExecutionResponse, error,
			) {
				return &gent.ToolExecutionResponse{Status: gent.ToolExecuted,
					Parts: []gent.ContentPart{gent.TextPart(input.ID)}}, nil
			}).MustBuild()
			var chain gent.ToolChain
			if tc.in.call.Name == "execute_tool" {
				search := toolchain.NewSearch(toolchain.SearchHintSimpleList).
					RegisterEngine(toolchain.NewRegexToolSearcher())
				search.RegisterTool(tool)
				require.NoError(t, search.Initialize())
				chain = search
			} else {
				chain = toolchain.NewJsToolChainWrapper(toolchain.New().RegisterTool(tool))
			}
			h := genttest.NewHarness(t, genttest.Script{tc.in.call, genttest.Answer{Text: "Done"}})
			db := &store{registry: gent.NewCodecRegistry()}
			require.NoError(t, chain.RegisterCodecs(db.registry))
			var selected gent.ToolCalls
			strategy := policyFunc(func(ctx context.Context, s *gent.CompactionSession) (
				*gent.CompactionPlan, error,
			) {
				selected = s.ToolCalls(s.Work)
				require.Len(t, selected, len(tc.want.names))
				for _, call := range selected {
					group, err := s.Exchange(call)
					if tc.want.isolated {
						require.NoError(t, err)
						assert.Equal(t, s.Work, group)
					} else {
						assert.EqualError(t, err, fmt.Sprintf(
							"gent: cannot isolate tool call %q from its group", call.ToolCallId))
					}
				}
				return s.Compose(s.Users, s.Work)
			})
			cfg := &gent.Config{Runtime: h.Runtime(), ToolChain: chain, Codecs: db.registry, Recorder: db,
				CompactionTrigger:  compaction.NewStatThresholdTrigger().OnCounter(gent.SCIterations, 1),
				CompactionStrategy: strategy}
			runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()), cfg)
			_, _, err := runner.Run(t.Context(), "dispatch", gent.NewTask(gent.TextPart("Check.")))
			require.NoError(t, err)
			id := db.rows[0].Batch(t, db.registry).RunId
			view := genttest.FromStoredBatches(t, db.registry, id, db.rows).RunView(t)
			all := view.ToolCalls()
			require.Len(t, all, len(tc.want.names))
			var names, answers []string
			var ids, archiveIds []string
			for _, call := range all {
				archiveIds = append(archiveIds, call.ToolCallId)
			}
			for _, call := range selected {
				names = append(names, call.Name)
				ids = append(ids, call.ToolCallId)
				if call.Name == "read" {
					answers = append(answers, gent.ContentText(call.Result))
					_, err := gent.ToolInputValue[*args](gent.NewCodecRegistry(), call)
					assert.Error(t, err)
					arg, err := gent.ToolInputValue[*args](db.registry, call)
					require.NoError(t, err)
					assert.Equal(t, arg.ID, gent.ContentText(call.Result))
				}
			}
			assert.Equal(t, tc.want.names, names)
			assert.Equal(t, tc.want.answers, answers)
			assert.ElementsMatch(t, ids, archiveIds)
			assert.Equal(t, len(ids), len(slices.Compact(ids)))
		})
	}
}
