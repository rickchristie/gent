package compaction_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/format"
	"github.com/rickchristie/gent/genttest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Keep two independent summaries of A and B. The next call can use either, both or
// neither. Only a selected summary can establish that an exchange was already supplied.
func TestSummaryCoverageFollowsSelectedSources(t *testing.T) {
	type input struct{ prior []int }
	type expected struct{ third []int }
	type row struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []row{
		{"merge", input{[]int{1, 2}}, expected{[]int{3}}},
		{"first", input{[]int{1}}, expected{[]int{2, 3}}},
		{"second", input{[]int{2}}, expected{[]int{1, 3}}},
		{"neither", input{}, expected{[]int{1, 2, 3}}},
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
				fresh, err := s.Summarize(ctx, s.InOrder(prior, work), &gent.SummaryOptions{
					ModelId: "summary", TextFormat: format.NewXML(),
					SystemPrompt: "Summarize.", UserPrompt: "%s | %s",
				})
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
			assert.Equal(t, want, requestText(h.ModelRequests("summary")))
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
	var previous, work string
	for i, n := range prior {
		previous += fmt.Sprintf(`### Message %d

Role: ai
%s

`, i+1, summaryText(n))
	}
	if previous == "" {
		previous = "None (first compaction)."
	}
	for i, n := range newWork {
		id := label(run, n)
		work += fmt.Sprintf(`### Message %d

Role: ai
Tool call %q: remember
Arguments: {}
Role: tool
Tool result %q: remember
Saved.

`, i+1, id, id)
	}
	return []string{"system Summarize.", fmt.Sprintf(`human ## Existing Summary

%s | %s`, previous, work)}
}
