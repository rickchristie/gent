package compaction_test

import (
	"context"
	"slices"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/compaction"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The Runner gives each response its own message ID. Read that ID before compaction
// so a new or reordered item with identical text fails the request comparison.
func priorAnswers(t *testing.T, execCtx *gent.ExecutionContext, text string) []*gent.ModelMessage {
	t.Helper()
	entries, err := execCtx.Scratchpad()
	require.NoError(t, err)
	var answers []*gent.ModelMessage
	for _, entry := range entries {
		for _, m := range entry.Messages {
			if m.Role != gent.ChatMessageTypeAI {
				continue
			}
			item := m.Parts[0].(*gent.AssistantContent)
			answers = append(answers, &gent.ModelMessage{
				Role: gent.ChatMessageTypeAI, Parts: []gent.ContentPart{&gent.AssistantContent{
					Type: gent.AssistantContentFinalAnswerCandidate, MessageId: item.MessageId,
					Content: []gent.ContentPart{gent.TextPart(text)},
				}},
			})
		}
	}
	return answers
}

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
			standard := compaction.NewSummarization("summary").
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
				{"human Old", "human Same", "human " + summaryText(1)},
				slices.Concat(tc.want.prior, []string{
					"human Same", "human Keep all of this.", "human " + summaryText(2),
				}),
			}, requestText(h.ModelRequests(gent.DefaultModelId)))
		})
	}
}

// The user can quote a summary exactly. Only the synthetic copy belongs to ActiveSummaries.
func TestSummaryIntroductionKeepsQuotedUserText(t *testing.T) {
	const quote = summaryIntro + `<prior_work_summary>
S1
</prior_work_summary>`
	h := genttest.NewHarness(t, genttest.Script{
		genttest.Answer{Text: "One"}, genttest.Answer{Text: "Two"},
	})
	h.ForModel("summary").Respond(genttest.Answer{Text: "S1"}, genttest.Answer{Text: "S2"})
	strategy := compaction.NewSummarization("summary").
		WithUserMessageRetention(&gent.RetentionPolicy{MaxBytes: len(quote), Marker: "!"}).
		WithPrompt("Update the handoff.")
	cfg := &gent.Config{Runtime: h.Runtime(), CompactionTrigger: eachTurn{},
		CompactionStrategy: strategy}
	runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()), cfg)
	execCtx, err := runner.NewExecutionContext(t.Context(), "quoted summary")
	require.NoError(t, err)
	defer execCtx.Release()
	_, _, err = runner.NewTurn(execCtx, gent.NewTask(gent.TextPart(quote)))
	require.NoError(t, err)
	previous := priorAnswers(t, execCtx, "One")
	require.Len(t, previous, 1)
	_, _, err = runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Next")))
	require.NoError(t, err)
	h.AssertAllResponsesUsed(t)
	main := h.ModelRequests(gent.DefaultModelId)
	require.Len(t, main, 2)
	assert.Equal(t, []*gent.ModelMessage{human(quote), human(quote)}, main[0].Messages)
	assert.Equal(t, []*gent.ModelMessage{human(quote), human("Next"),
		human(summaryIntro + `<prior_work_summary>
S2
</prior_work_summary>`)}, main[1].Messages)
	updates := h.ModelRequests("summary")
	require.Len(t, updates, 2)
	assert.Equal(t, []*gent.ModelMessage{human(quote), human(quote), previous[0],
		human("Next"), human("Update the handoff.")}, updates[1].Messages)
}

// Identical wording can be dropped from an earlier turn and kept in the current task.
// The assistant line is caller-supplied dialogue. Only the final answer came from the agent.
func TestSummarization_TaskAndEarlierMessages(t *testing.T) {
	h := genttest.NewHarness(t, genttest.Script{
		genttest.Answer{Text: "One"}, genttest.Answer{Text: "Two"},
	})
	h.ForModel("summary").Respond(genttest.Answer{Text: "S1"}, genttest.Answer{Text: "S2"})
	cfg := &gent.Config{Runtime: h.Runtime(), CompactionTrigger: eachTurn{},
		CompactionStrategy: compaction.NewSummarization("summary").
			WithUserMessageRetention(&gent.RetentionPolicy{MaxBytes: 5, Marker: "!"})}
	runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()), cfg)
	execCtx, err := runner.NewExecutionContext(t.Context(), "booking")
	require.NoError(t, err)
	defer execCtx.Release()
	_, _, err = runner.NewTurn(execCtx, &gent.Task{Messages: []*gent.ModelMessage{
		human("Same"), human("Keep"),
	}})
	require.NoError(t, err)
	previous := priorAnswers(t, execCtx, "One")
	require.Len(t, previous, 1)
	_, _, err = runner.NewTurn(execCtx, &gent.Task{Messages: []*gent.ModelMessage{
		gent.TextParts(gent.ChatMessageTypeAI, "I can book."), human("Same"),
	}})
	require.NoError(t, err)
	h.AssertAllResponsesUsed(t)
	requests := h.ModelRequests("summary")
	require.Len(t, requests, 2)
	assert.Equal(t, []*gent.ModelMessage{
		human("Same"), human("Keep"), human(summaryText(1)), previous[0],
		gent.TextParts(gent.ChatMessageTypeAI, "I can book."), human("Same"),
		human(compaction.DefaultSummarizationPrompt),
	}, requests[1].Messages)
	assert.Equal(t, []string{"human !", "human Keep", "ai I can book.", "human Same",
		"human " + summaryText(2)}, rolesAndText(h.ModelRequests(gent.DefaultModelId)[1].Messages))
}

func TestTaskWithAssistantDialogue(t *testing.T) {
	task := &gent.Task{Messages: []*gent.ModelMessage{
		human("Look up."), gent.TextParts(gent.ChatMessageTypeAI, "Found."), human("Explain."),
	}}
	summary := human(summaryText(1))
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
			standard := compaction.NewSummarization("summary").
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
				input, err := summaryInput(s, s.Active, compaction.DefaultSummarizationPrompt)
				require.NoError(t, err)
				result, err := s.Summarize(ctx, input, &gent.SummaryOptions{ModelId: "summary"})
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
