package compaction_test

import (
	"context"
	"slices"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/compaction"
	"github.com/rickchristie/gent/genttest"
	core "github.com/rickchristie/gent/internal/core"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSummaryWrapper(t *testing.T) {
	type input struct {
		wrap           func(string) string
		customStrategy bool
	}
	type expected struct{ body, err string }
	type testCase struct {
		name string
		in   input
		want expected
	}
	const body = `Confirmed.
  * Keep this detail.`
	const tagged = `<prior_work_summary>
Confirmed.
  * Keep this detail.
</prior_work_summary>`
	const blank = "gent: summary wrapper returned blank text"
	plain := func(s string) string { return s }
	heading := func(s string) string { return "## Earlier work — " + s }
	assert.Equal(t, tagged, compaction.DefaultSummaryWrapper(body))
	assert.PanicsWithValue(t, "gent: nil summary wrapper", func() {
		compaction.NewSummarization("summary").WithSummaryWrapper(nil)
	})
	for _, tc := range []testCase{
		{"default", input{}, expected{body: tagged}},
		{"custom", input{wrap: heading}, expected{body: "## Earlier work — " + body}},
		{"identity", input{wrap: plain}, expected{body: body}},
		{"custom strategy", input{plain, true}, expected{body: body}},
		{"empty", input{wrap: func(string) string { return "" }}, expected{err: blank}},
		{"blank", input{wrap: func(string) string { return "  " }}, expected{err: blank}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := tt.NewMockModel().AddResponse(body, 10, 5)
			execCtx := tt.NewContext(t, &gent.Config{Runtime: tt.Runtime(model)})
			defer execCtx.Release()
			entry := &gent.HistoryEntry{Messages: []*gent.MessageContent{{
				Role: gent.ChatMessageTypeHuman, Parts: []gent.ContentPart{gent.TextPart("Check.")},
			}}}
			require.NoError(t, execCtx.AppendRecord(entry, true))
			standard := compaction.NewSummarization(gent.DefaultModelId)
			var strategy gent.CompactionStrategy = standard
			if tc.in.customStrategy {
				strategy = policyFunc(func(ctx context.Context, session *gent.CompactionSession) (
					*gent.CompactionPlan, error,
				) {
					input, err := summaryInput(session, session.Active, compaction.DefaultSummarizationPrompt)
					if err != nil {
						return nil, err
					}
					msgs, err := session.Summarize(ctx, input, &gent.SummaryOptions{
						ModelId: gent.DefaultModelId, SummaryWrapper: tc.in.wrap,
					})
					if err != nil {
						return nil, err
					}
					return session.Compose(msgs)
				})
			} else if tc.in.wrap != nil {
				standard.WithSummaryWrapper(tc.in.wrap)
			}
			before := execCtx.ContextDraft()
			update, err := core.ProposeCompaction(execCtx, strategy)
			if tc.want.err != "" {
				assert.EqualError(t, err, tc.want.err)
				assert.Nil(t, update)
				assert.Equal(t, before, execCtx.ContextDraft())
				return
			}
			require.NoError(t, err)
			require.NoError(t, execCtx.UpdateHistory(*update))
			active, err := execCtx.Scratchpad()
			require.NoError(t, err)
			require.Len(t, active, 1)
			assert.Equal(t, []*gent.MessageContent{{Role: gent.ChatMessageTypeHuman,
				Parts: []gent.ContentPart{gent.TextPart(summaryIntro + tc.want.body)}}},
				active[0].Messages)
		})
	}
}

func TestAcceptedSummaryKeepsWrapper(t *testing.T) {
	newWorker := func(wrap func(string) string) *worker {
		r := &renders{}
		strategy := compaction.NewSummarization("summary").
			WithContextRefresh("static", r.refresh).
			WithContextRefresh(memoryKey, r.refresh).
			WithSummaryWrapper(wrap)
		return refreshWorker(t, r, strategy)
	}
	w := newWorker(func(s string) string { return "Original: " + s })
	w.db.losePlanAck = true
	_, result, err := startRefresh(t, w)
	require.ErrorIs(t, err, stop)
	require.Nil(t, result)
	const firstText = summaryIntro + "Original: S1"
	const nextText = summaryIntro + "Replacement: S2"
	n := len(w.db.rows)
	require.Greater(t, n, 1)
	for _, start := range []int{0, 1, n} {
		var calls []string
		fresh := newWorker(func(s string) string {
			calls = append(calls, s)
			return "Replacement: " + s
		})
		state := load(t, fresh, w.db, n, start)
		answer, _, err := fresh.runner.Resume(t.Context(), state)
		require.NoError(t, err)
		assert.Equal(t, "Done.", answer)
		assert.Equal(t, []string{"S2"}, calls)
		fresh.h.AssertAllResponsesUsed(t)
		summaries := fresh.h.ModelRequests("summary")
		require.Len(t, summaries, 1)
		require.Greater(t, len(summaries[0].Messages), 5)
		assert.Equal(t, human(firstText), summaries[0].Messages[5])
		requests := fresh.h.ModelRequests(gent.DefaultModelId)
		require.Len(t, requests, 2)
		for i, text := range []string{firstText, nextText} {
			msgs := requests[i].Messages
			require.NotEmpty(t, msgs)
			assert.Equal(t, human(text), msgs[len(msgs)-1])
		}
		rows := slices.Concat(w.db.rows, fresh.db.rows)
		p := genttest.FromStoredBatches(t, fresh.db.registry, state.RunId(), rows)
		view := p.RunView(t)
		var saved []string
		for _, e := range view.History.Entries {
			if e.Kind == gent.HistorySummary {
				saved = append(saved, gent.ContentText(e.Messages[0].Parts))
			}
		}
		assert.Equal(t, []string{firstText, nextText}, saved)
		_, err = fresh.db.registry.MarshalRunViewDisplay(view)
		require.NoError(t, err)
		assert.Equal(t, []string{"S2"}, calls)
	}
}
