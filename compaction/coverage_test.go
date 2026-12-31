package compaction_test

import (
	"context"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/genttest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Keep two independent summaries of A and B. The next call can use either, both or
// neither. Only a selected summary can establish that an exchange was already supplied.
func TestSummaryCoverageFollowsSelectedSources(t *testing.T) {
	type input struct {
		prior       []int
		repeatFirst bool
	}
	type expected struct{ third []int }
	type row struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []row{
		{"merge", input{prior: []int{1, 2}}, expected{[]int{3}}},
		{"first", input{prior: []int{1}}, expected{[]int{2, 3}}},
		{"second", input{prior: []int{2}}, expected{[]int{1, 3}}},
		{"neither", input{}, expected{[]int{1, 2, 3}}},
		{"deliberately repeat a covered exchange", input{prior: []int{1, 2}, repeatFirst: true},
			expected{[]int{3, 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			r, observer, db := rollingRunner(t, h, "", true)
			observer.base = policyFunc(func(ctx context.Context, s *gent.CompactionSession) (
				*gent.CompactionPlan, error,
			) {
				n := len(observer.seen)
				prior, work := s.ActiveSummaries, s.Work
				switch n {
				case 2:
					prior = nil
					_, work = s.Split(s.Work, 1)
				case 3:
					require.Len(t, prior, 2)
					prior = nil
					for _, j := range tc.in.prior {
						prior = append(prior, s.ActiveSummaries[j-1])
					}
				}
				messages, err := s.SummaryMessages(s.InOrder(prior, work))
				if err != nil {
					return nil, err
				}
				// A strategy can explicitly add work after preparation. Summarize must
				// preserve this exact order, even when a prior summary covered that work.
				if n == 3 && tc.in.repeatFirst {
					first, err := s.Exchange(s.ToolCalls(work)[0])
					if err != nil {
						return nil, err
					}
					again, err := s.SummaryMessages(first)
					if err != nil {
						return nil, err
					}
					messages = append(messages, again...)
				}
				messages = append(messages, s.Message(human("Summarize.")))
				fresh, err := s.Summarize(ctx, messages, &gent.SummaryOptions{ModelId: "summary"})
				if err != nil {
					return nil, err
				}
				if n == 2 {
					return s.Compose(s.ActiveSummaries, fresh, s.Work)
				}
				return s.Compose(fresh, s.Work)
			})
			answer, _, err := r.Run(t.Context(), "coverage", gent.NewTask(gent.TextPart("Go")))
			require.NoError(t, err)
			assert.Equal(t, "Done.", answer)
			h.AssertAllResponsesUsed(t)
			id := db.rows[0].Batch(t, db.registry).RunId
			want := [][]string{
				coverageRequest(id, nil, []int{1}),
				coverageRequest(id, nil, []int{2}),
				coverageRequest(id, tc.in.prior, tc.want.third),
				coverageRequest(id, []int{3}, []int{4}),
			}
			assert.Equal(t, want, summaryTrace(h.ModelRequests("summary")))
			view := genttest.FromStoredBatches(t, db.registry, id, db.rows).RunView(t)
			var work, summaries []gent.EntryId
			var links [][]gent.EntryId
			for _, e := range view.History.Entries {
				if e.Kind == gent.HistorySummary {
					summaries = append(summaries, e.Id)
					links = append(links, e.Replaces)
				} else if len(e.Messages) == 2 && e.Messages[1].Role == gent.ChatMessageTypeTool {
					work = append(work, e.Id)
				}
			}
			require.Len(t, work, 4)
			require.Len(t, summaries, 4)
			var third []gent.EntryId
			for _, n := range tc.in.prior {
				third = append(third, summaries[n-1])
			}
			for _, n := range tc.want.third {
				third = append(third, work[n-1])
			}
			assert.Equal(t, [][]gent.EntryId{{work[0]}, {work[1]}, third,
				{summaries[2], work[3]}}, links)
		})
	}
}

func coverageRequest(run string, prior, newWork []int) []string {
	var messages []string
	for _, n := range prior {
		messages = append(messages, "human "+summaryText(n))
	}
	for _, n := range newWork {
		id := label(run, n)
		messages = append(messages, "ai "+id+" remember {}", "tool "+id+" remember Saved.")
	}
	return append(messages, "human Summarize.")
}
