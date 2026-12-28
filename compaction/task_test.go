package compaction_test

import (
	"context"
	"slices"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/compaction"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/format"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOnlyEarlierPromptsUseTheAllowance(t *testing.T) {
	type input struct {
		limit int
		omit  bool
	}
	type expected struct {
		prior []string
	}
	type row struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []row{
		{"exact fit", input{7, false}, expected{[]string{"human Old", "human Same"}}},
		{"one byte over", input{6, false}, expected{[]string{"human !", "human Same"}}},
		{"notice only", input{1, false}, expected{[]string{"human !"}}},
		{"custom retention", input{7, true}, expected{[]string{"human !"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := genttest.NewHarness(t, genttest.Script{
				genttest.Answer{Text: "One"}, genttest.Answer{Text: "Two"},
			})
			h.ForModel("summary").Respond(genttest.Answer{Text: "S1"}, genttest.Answer{Text: "S2"})
			policy := &gent.RetentionPolicy{MaxBytes: tc.in.limit, Marker: "!"}
			var seen [][]string
			if tc.in.omit {
				policy.Strategy = selectUsers(func(in *gent.RetentionInput) (gent.Messages, error) {
					seen = append(seen, messageText(in.Messages))
					return nil, nil
				})
			}
			standard := compaction.NewSummarization("summary", format.NewXML()).
				WithUserMessageRetention(policy)
			runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
				&gent.Config{Runtime: h.Runtime(), CompactionTrigger: eachTurn{},
					CompactionStrategy: standard})
			execCtx, err := runner.NewExecutionContext(t.Context(), tc.name)
			require.NoError(t, err)
			defer execCtx.Release()
			for i, messages := range [][]*gent.ModelMessage{
				{human("Old"), human("Same")}, {human("Same"), human("Keep all of this.")},
			} {
				answer, _, err := runner.NewTurn(execCtx, &gent.Task{Messages: messages})
				require.NoError(t, err)
				assert.Equal(t, []string{"One", "Two"}[i], answer)
			}
			h.AssertAllResponsesUsed(t)
			if tc.in.omit {
				assert.Equal(t, [][]string{nil, {"Old", "Same"}}, seen)
			}
			assert.Equal(t, [][]string{
				{"human Old", "human Same", "ai " + summaryText(1)},
				slices.Concat(tc.want.prior, []string{
					"human Same", "human Keep all of this.", "ai " + summaryText(2),
				}),
			}, requestText(h.ModelRequests(gent.DefaultModelId)))
		})
	}
}

func TestTaskWithAssistantDialogue(t *testing.T) {
	task := &gent.Task{Messages: []*gent.ModelMessage{
		human("Look up."), gent.TextParts(gent.ChatMessageTypeAI, "Found."), human("Explain."),
	}}
	summary := gent.TextParts(gent.ChatMessageTypeAI, summaryText(1))
	type input struct {
		recent int
		custom bool
	}
	type expected struct {
		messages []*gent.ModelMessage
	}
	type row struct {
		name string
		in   input
		want expected
	}
	whole := expected{slices.Concat(task.Messages, []*gent.ModelMessage{summary})}
	for _, tc := range []row{
		{"assistant dialogue stays in place", input{0, false}, whole},
		{"no duplicate in recent work", input{1, false}, whole},
		{"custom summary only", input{0, true}, expected{[]*gent.ModelMessage{summary}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := genttest.NewHarness(t, genttest.Script{genttest.Answer{Text: "Done."}})
			h.ForModel("summary").Respond(genttest.Answer{Text: "S1"})
			standard := compaction.NewSummarization("summary", format.NewXML()).
				WithKeepRecent(tc.in.recent)
			strategy := policyFunc(func(ctx context.Context, s *gent.CompactionSession) (
				*gent.CompactionPlan, error,
			) {
				work, err := s.Remove(s.Work, s.Task...)
				require.NoError(t, err)
				imported, err := s.Intersect(s.Work, s.Task...)
				require.NoError(t, err)
				assert.Empty(t, work)
				assert.Equal(t, s.Task[1:2], imported)
				overwrite(imported)
				assert.Equal(t, s.Task[1:2], s.Work)
				if !tc.in.custom {
					return standard.Compact(ctx, s)
				}
				result, err := s.Summarize(ctx, s.Active, &gent.SummaryOptions{
					ModelId: "summary", TextFormat: format.NewXML(),
				})
				if err != nil {
					return nil, err
				}
				return s.Compose(result)
			})
			runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
				&gent.Config{Runtime: h.Runtime(), CompactionTrigger: eachTurn{},
					CompactionStrategy: strategy})
			answer, _, err := runner.Run(t.Context(), tc.name, task)
			require.NoError(t, err)
			assert.Equal(t, "Done.", answer)
			h.AssertAllResponsesUsed(t)
			requests := h.ModelRequests(gent.DefaultModelId)
			require.Len(t, requests, 1)
			assert.Equal(t, tc.want.messages, requests[0].Messages)
		})
	}
}
