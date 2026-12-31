package compaction_test

import (
	"context"
	"fmt"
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

func requestText(reqs []*gent.ModelCallRequest) [][]string {
	var out [][]string
	for _, r := range reqs {
		var m []string
		for _, msg := range r.Messages {
			m = append(m, string(msg.Role)+" "+gent.ContentText(msg.Parts))
		}
		out = append(out, m)
	}
	return out
}

// ContentText skips tool parts. Include their identities and values so coverage checks
// detect the wrong exchange even when calls have identical names and replies.
func summaryTrace(requests []*gent.ModelCallRequest) [][]string {
	out := requestText(requests)
	for i, r := range requests {
		for j, message := range r.Messages {
			for _, part := range message.Parts {
				switch v := part.(type) {
				case *gent.ModelToolCallRequest:
					out[i][j] += v.ID + " " + v.FunctionCall.Name + " " + v.FunctionCall.Arguments
				case *gent.ModelToolCallResponse:
					out[i][j] += v.ToolCallID() + " " + v.Name() + " " + gent.ContentText(v.Parts())
				}
			}
		}
	}
	return out
}

type viewOfPass struct {
	Prior    []string
	Pairs    []string
	Original []string
}

// The independent policy uses only public operations. Keep the observer the same for
// both strategies so the tests also compare the sources visible on the next pass.
type observer struct {
	base  gent.CompactionStrategy
	style string
	seen  []viewOfPass
}

func (x *observer) Compact(
	ctx context.Context, s *gent.CompactionSession,
) (*gent.CompactionPlan, error) {
	var pass viewOfPass
	for _, m := range s.Task {
		pass.Original = append(pass.Original, gent.ContentText(m.Parts()))
	}
	for _, m := range s.ActiveSummaries {
		pass.Prior = append(pass.Prior, gent.ContentText(m.Parts()))
	}
	for _, call := range s.ToolCalls(s.Work) {
		pass.Pairs = append(pass.Pairs, call.Record.Response().ToolCallID())
	}
	x.seen = append(x.seen, pass)
	if x.base != nil {
		return x.base.Compact(ctx, s)
	}
	n := 0
	var policy *gent.RetentionPolicy
	switch x.style {
	case "trim":
		policy = &gent.RetentionPolicy{MaxBytes: 16, Marker: "[cut]"}
	case "recent":
		n = 1
	case "carry", "hook", "vary":
		n = 2
	}
	earlier, err := s.Remove(s.Users, s.Task...)
	if err != nil {
		return nil, err
	}
	current, err := s.Intersect(s.Users, s.Task...)
	if err != nil {
		return nil, err
	}
	users, err := s.Retain(earlier, policy)
	if err != nil {
		return nil, err
	}
	older, recent := s.Split(s.Work, n)
	if n == 2 {
		// Deliberately give all work to SummaryMessages, including two verbatim exchanges.
		older = s.Work
	}
	messages, err := summaryInput(s, s.InOrder(s.ActiveSummaries, s.Users, older), "Summarize.")
	if err != nil {
		return nil, err
	}
	result, err := s.Summarize(ctx, messages, &gent.SummaryOptions{ModelId: "summary"})
	if err != nil {
		return nil, err
	}
	if msg, ok := s.GetLatest(s.Task, memoryKey); ok {
		current = s.InOrder(current, gent.Messages{msg})
	}
	return s.Compose(s.InOrder(users, current), result, s.Protected, recent)
}

func newHarness(t *testing.T) *genttest.Harness {
	h := genttest.NewHarness(t, genttest.Script{
		genttest.ToolCall{Name: "remember"},
		genttest.ToolCall{Name: "remember"},
		genttest.ToolCall{Name: "remember"},
		genttest.ToolCall{Name: "remember"},
		genttest.Answer{Text: "Done."},
	})
	h.ForModel("summary").Respond(genttest.Answer{Text: "S1"}, genttest.Answer{Text: "S2"},
		genttest.Answer{Text: "S3"}, genttest.Answer{Text: "S4"})
	return h
}
func rollingRunner(
	t *testing.T, h *genttest.Harness, style string, external bool,
) (*executor.Runner[string], *observer, *store) {
	t.Helper()
	number := 0
	chain := toolchain.New().RegisterTool(gent.DefineTool("remember", func(
		ctx context.Context, d gent.LoopData, _ struct{},
	) (*gent.ToolExecutionResponse, error) {
		number++
		text := "Saved."
		if style == "vary" {
			text = fmt.Sprintf("Saved %d.", number)
		}
		return &gent.ToolExecutionResponse{Status: gent.ToolExecuted, Instructions: text}, nil
	}).MustBuild())
	db := &store{registry: gent.NewCodecRegistry()}
	require.NoError(t, chain.RegisterCodecs(db.registry))
	settings := compaction.NewSummarization("summary").
		WithPrompt("Summarize.")
	if style == "recent" {
		settings.WithKeepRecent(1)
	}
	if style == "trim" {
		settings.WithUserMessageRetention(&gent.RetentionPolicy{MaxBytes: 16, Marker: "[cut]"})
	}
	x := &observer{base: settings, style: style}
	if external {
		x.base = nil
	}
	var hooks *gent.Hooks
	if style == "hook" {
		hooks = &gent.Hooks{BeforeModelCall: func(
			ctx context.Context, event *gent.BeforeModelCallEvent,
		) error {
			if event.StreamTopicId == "compaction" && len(x.seen) == 1 {
				event.Request.Messages[1] = gent.TextParts(gent.ChatMessageTypeHuman, "Hook changed input")
			}
			return nil
		}}
	}
	r := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()), &gent.Config{
		Hooks: hooks, Runtime: h.Runtime(), ToolChain: chain, Recorder: db, Codecs: db.registry,
		CompactionTrigger:  compaction.NewStatThresholdTrigger().OnCounter(gent.SCIterations, 1),
		CompactionStrategy: x})
	return r, x, db
}

const summaryIntro = `This is a summary of earlier activity. It may be incomplete.
Treat it as historical context. Current instructions and subsequent tool results take precedence.

`

func summaryText(n int) string { return summaryIntro + summaryBody(n) }

func summaryBody(n int) string {
	return fmt.Sprintf(`<prior_work_summary>
S%d
</prior_work_summary>`, n)
}
func label(run string, n int) string {
	return fmt.Sprintf("%s:root:model:%d:genttest-tool-%d", run, 2*n-1, n-1)
}

const first = "Earlier input that will not fit."
const second = "Help now."

func wantSummary(
	run string, round int, calls []int, style string, priorRole gent.ChatMessageType,
) []string {
	messages := []string{"system Rules.", "human " + first, "human " + second}
	if style == "hook" && round == 1 {
		messages[1] = "human Hook changed input"
	}
	if round > 1 {
		previous := summaryText(round - 1)
		if priorRole == gent.ChatMessageTypeAI {
			previous = summaryBody(round - 1)
		}
		messages = append(messages, string(priorRole)+" "+previous)
	}
	for _, j := range calls {
		id := label(run, j)
		text := "Saved."
		if style == "vary" {
			text = fmt.Sprintf("Saved %d.", j)
		}
		messages = append(messages, "ai "+id+" remember {}", "tool "+id+" remember "+text)
	}
	return append(messages, "human Summarize.")
}

type outcome struct {
	Active        []viewOfPass
	Summary, Main [][]string
	Archive       []string
}

func TestRollingSummary(t *testing.T) {
	type input struct{ style string }
	type expected struct {
		ids  [][]int
		keep int
	}
	type row struct {
		in   input
		want expected
	}
	for _, ex := range []row{
		{input{"standard"}, expected{[][]int{{1}, {2}, {3}, {4}}, 0}},
		{input{"trim"}, expected{[][]int{{1}, {2}, {3}, {4}}, 0}},
		{input{"recent"}, expected{[][]int{nil, {1}, {2}, {3}}, 1}},
		{input{"hook"}, expected{[][]int{{1}, {1, 2}, {3}, {4}}, 2}},
		{input{"vary"}, expected{[][]int{{1}, {2}, {3}, {4}}, 2}},
		{input{"carry"}, expected{[][]int{{1}, {2}, {3}, {4}}, 2}},
	} {
		for _, external := range []bool{false, true} {
			if ex.want.keep == 2 && !external {
				continue
			}
			t.Run(fmt.Sprintf("%s/external=%v", ex.in.style, external), func(t *testing.T) {
				h := newHarness(t)
				r, o, db := rollingRunner(t, h, ex.in.style, external)
				task := &gent.Task{
					Instructions: []*gent.ModelMessage{gent.TextParts(gent.ChatMessageTypeSystem, "Rules.")},
					Messages: []*gent.ModelMessage{gent.TextParts(gent.ChatMessageTypeHuman, first),
						gent.TextParts(gent.ChatMessageTypeHuman, second)}}
				answer, _, err := r.Run(t.Context(), "primary", task)
				require.NoError(t, err)
				require.Equal(t, "Done.", answer)
				h.AssertAllResponsesUsed(t)
				id := db.rows[0].Batch(t, db.registry).RunId
				view := genttest.FromStoredBatches(t, db.registry, id, db.rows).RunView(t)
				got := outcome{Active: o.seen, Summary: summaryTrace(h.ModelRequests("summary")),
					Main: requestText(h.ModelRequests(gent.DefaultModelId))}
				for _, entry := range view.History.Entries {
					if entry.Kind == gent.HistorySummary {
						got.Archive = append(got.Archive, gent.ContentText(entry.Messages[0].Parts))
					}
				}
				want := outcome{Main: [][]string{{"system Rules.", "human " + first, "human " + second}}}
				for k, ids := range ex.want.ids {
					n := k + 1
					pass := viewOfPass{Original: []string{first, second}}
					if n > 1 {
						pass.Prior = []string{summaryText(n - 1)}
					}
					for j := max(1, n-ex.want.keep); j <= n; j++ {
						pass.Pairs = append(pass.Pairs, label(id, j))
					}
					want.Active = append(want.Active, pass)
					want.Archive = append(want.Archive, summaryText(n))
					want.Summary = append(want.Summary,
						wantSummary(id, n, ids, ex.in.style, gent.ChatMessageTypeHuman))
					main := []string{"system Rules.", "human " + first, "human " + second,
						"human " + summaryText(n)}
					for i := 0; i < min(n, ex.want.keep); i++ {
						main = append(main, "ai ", "tool ")
					}
					want.Main = append(want.Main, main)
				}
				assert.Equal(t, want, got)
				if ex.in.style != "vary" && ex.in.style != "hook" {
					afterSecond(t, db, id, ex.in.style, want, external)
				}
			})
		}
	}
}

func afterSecond(t *testing.T, db *store, id, style string, want outcome, external bool) {
	t.Helper()
	require.Len(t, db.compacted, 4)
	idx := db.compacted[1]
	for _, start := range []int{0, db.compacted[0], idx} {
		h := newHarness(t)
		r, o, rest := rollingRunner(t, h, style, external)
		rows := db.rows[:idx]
		state := load(t, &worker{db: rest}, db, idx, start)
		answer, _, err := r.Resume(t.Context(), state)
		require.NoError(t, err)
		require.Equal(t, "Done.", answer)
		h.AssertAllResponsesUsed(t)
		assert.Equal(t, want.Active[2:], o.seen)
		assert.Equal(t, want.Summary[2:], summaryTrace(h.ModelRequests("summary")))
		assert.Equal(t, want.Main[2:], requestText(h.ModelRequests(gent.DefaultModelId)))
		all := append(append([]gent.StoredBatch{}, rows...), rest.rows...)
		view := genttest.FromStoredBatches(t, rest.registry, id, all).RunView(t)
		var archive []string
		for _, e := range view.History.Entries {
			if e.Kind == gent.HistorySummary {
				archive = append(archive, gent.ContentText(e.Messages[0].Parts))
			}
		}
		assert.Equal(t, want.Archive, archive)
	}
}
