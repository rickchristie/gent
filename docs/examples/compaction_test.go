package examples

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

func TestProgressRefresh(t *testing.T) {
	type input struct{ custom, plain bool }
	type expected struct {
		extra   []*gent.ModelMessage
		summary string
	}
	type row struct {
		name string
		in   input
		want expected
	}
	const tagged = `<prior_work_summary>
Checked.
</prior_work_summary>`
	for _, tc := range []row{
		{"standard", input{}, expected{summary: tagged}},
		{"plain summary", input{plain: true}, expected{summary: "Checked."}},
		{"custom", input{custom: true}, expected{[]*gent.ModelMessage{
			gent.TextParts(gent.ChatMessageTypeHuman, "Check the file count."),
		}, tagged}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// docs:start refresh-setup
			codecs, err := progressCodecs()
			require.NoError(t, err)
			data := &LoopData{Progress: Progress{Files: 10}, codecs: codecs}
			task, err := reviewTask(data)
			require.NoError(t, err)
			h := genttest.NewHarness(t, genttest.Script{
				genttest.ToolCall{Name: "mark_checked"}, genttest.Answer{Text: "11 files."},
			})
			h.ForModel("summary").Respond(genttest.Answer{Text: "Checked."})
			chain := toolchain.New().
				RegisterTool(gent.DefineTool("mark_checked", markChecked).MustBuild())
			cfg := &gent.Config{Codecs: codecs, Runtime: h.Runtime(), ToolChain: chain}
			compactReview(cfg)
			// docs:end refresh-setup
			if tc.in.plain {
				// docs:start summary-wrapper
				cfg.CompactionStrategy = compaction.NewSummarization("summary").
					WithContextRefresh(progressKey, refreshProgress).
					WithSummaryWrapper(func(summary string) string {
						return summary
					})
				// docs:end summary-wrapper
			}
			if tc.in.custom {
				cfg.CompactionStrategy = &ReviewStrategy{Summary: &gent.SummaryOptions{
					ModelId: "summary",
				}}
			}
			// docs:start refresh-run
			loop := react.NewLoop(gent.DefaultModelId, output.NewTextOutput())
			runner := executor.NewRunner(loop, cfg)
			answer, _, err := runner.Run(t.Context(), "review", task)
			require.NoError(t, err)
			assert.Equal(t, "11 files.", answer)
			// docs:end refresh-run
			h.AssertAllResponsesUsed(t)
			reqs := h.ModelRequests(gent.DefaultModelId)
			require.Len(t, reqs, 2)
			const body = `Application data. For each key, use the highest revision as a complete replacement.
Earlier revisions only explain past actions.
<context key="review:progress" revision="2">Files checked: 11</context>`
			want := []*gent.ModelMessage{task.Instructions[0],
				gent.TextParts(gent.ChatMessageTypeHuman, body), task.Messages[1]}
			want = append(want, tc.want.extra...)
			want = append(want, gent.TextParts(gent.ChatMessageTypeHuman,
				`This is a summary of earlier activity. It may be incomplete.
Treat it as historical context. Current instructions and subsequent tool results take precedence.

`+tc.want.summary))
			assert.Equal(t, want, reqs[1].Messages)
		})
	}
}

type keepPolicy struct{}

func (keepPolicy) Compact(
	ctx context.Context, s *gent.CompactionSession,
) (*gent.CompactionPlan, error) {
	work, policy, err := latestRead(s)
	if err != nil {
		return nil, err
	}
	return s.Compose(s.Users, s.Protected, s.InOrder(work, policy))
}

func TestLatestRead(t *testing.T) {
	h := genttest.NewHarness(t, genttest.Script{
		genttest.ToolCall{Name: "get_policy"}, genttest.ToolCall{Name: "get_policy"},
		genttest.Answer{Text: "Ready."},
	})
	reads := 0
	get := gent.DefineTool("get_policy", func(context.Context, gent.LoopData, struct{}) (
		*gent.ToolExecutionResponse, error,
	) {
		reads++
		return &gent.ToolExecutionResponse{Status: gent.ToolExecuted,
			Parts: []gent.ContentPart{gent.TextPart(fmt.Sprint(reads))}}, nil
	}).MustBuild()
	runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
		&gent.Config{Runtime: h.Runtime(), ToolChain: toolchain.New().RegisterTool(get),
			CompactionTrigger:  compaction.NewStatThresholdTrigger().OnCounter(gent.SCIterations, 1),
			CompactionStrategy: keepPolicy{}})
	_, _, err := runner.Run(t.Context(), "review", gent.NewTask(gent.TextPart("Read policy.")))
	require.NoError(t, err)
	h.AssertAllResponsesUsed(t)
	reqs := h.ModelRequests(gent.DefaultModelId)
	require.Len(t, reqs, 3)
	for i, req := range reqs[1:] {
		require.Len(t, req.Messages, 3)
		reply := req.Messages[2].Parts[0].(*gent.ModelToolCallResponse)
		assert.Equal(t, []gent.ContentPart{gent.TextPart(fmt.Sprint(i + 1))}, reply.Parts())
	}
}
