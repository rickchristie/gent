package compaction_test

import (
	"context"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/compaction"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
)

type alwaysCompact struct{}

func (alwaysCompact) ShouldCompact(*gent.ExecutionContext) (bool, error) { return true, nil }
func (alwaysCompact) NotifyCompacted(*gent.ExecutionContext) error       { return nil }

func TestSummarizationIncludesCachedTextBeforeRetention(t *testing.T) {
	type input struct{ part gent.ContentPart }
	type expected struct {
		messages [][]*gent.ModelMessage
		value    string
		err      error
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	text := gent.TextPart("Remember ABCDEFG")
	cache := &gent.CacheControl{Type: "ephemeral"}
	check := func(name string, part gent.ContentPart) testCase {
		return testCase{name, input{part}, expected{messages: [][]*gent.ModelMessage{{
			{Role: gent.ChatMessageTypeHuman, Parts: []gent.ContentPart{
				gent.TextPart("Before"), part, gent.TextPart("After"),
			}},
			human(compaction.DefaultSummarizationPrompt),
		}}, value: "Done"}}
	}
	cases := []testCase{
		check("plain text", text),
		check("value cache", gent.CachedContent{ContentPart: text, CacheControl: cache}),
		check("pointer cache", &gent.CachedContent{ContentPart: text, CacheControl: cache}),
		check("nested cache", gent.CachedContent{ContentPart: &gent.CachedContent{
			ContentPart: &gent.TextContent{Text: "Remember ABCDEFG"}, CacheControl: cache},
			CacheControl: cache}),
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			codecs := gent.NewCodecRegistry()
			recorder := &nativeSummaryRecorder{codecs: codecs}
			summary := tt.NewMockModel().AddResponse("Keep ABCDEFG.", 0, 0)
			model := tt.NewMockModel().AddResponse("Done", 0, 0)
			strategy := compaction.NewSummarization("summary").
				WithUserMessageRetention(&gent.RetentionPolicy{
					MaxBytes: 1, Marker: "!"})
			runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
				&gent.Config{
					Runtime: gent.NewRuntime(gent.ModelRegistry{gent.DefaultModelId: model, "summary": summary}),
					Codecs:  codecs, Recorder: recorder, CompactionTrigger: alwaysCompact{},
					CompactionStrategy: strategy})
			execCtx, err := runner.NewExecutionContext(context.Background(), test.name)
			if !assert.NoError(t, err) {
				return
			}
			defer execCtx.Release()
			parts := []gent.ContentPart{gent.TextPart("Before"), test.input.part, gent.TextPart("After")}
			value, result, err := runner.NewTurn(execCtx, gent.NewTask(parts...))
			assert.Equal(t, test.expected, expected{summary.CapturedMessages, value, err})
			assert.Equal(t, &gent.ExecutionResult{Status: gent.ExecutionFinished,
				TurnId: execCtx.TurnId(), TerminationReason: gent.TerminationSuccess,
				Output: []gent.ContentPart{gent.TextPart("Done")}}, result)
			assert.Equal(t, [][]*gent.ModelMessage{{
				{Role: gent.ChatMessageTypeHuman, Parts: parts},
				human(summaryIntro + `<prior_work_summary>
Keep ABCDEFG.
</prior_work_summary>`),
			}}, model.CapturedMessages)
			var originals []*gent.MessageContent
			for _, entry := range recorder.view.History.Entries {
				if entry.Origin == gent.RecordUserInput {
					originals = append(originals, entry.Messages...)
				}
			}
			assert.Equal(t, []*gent.MessageContent{{Role: gent.ChatMessageTypeHuman, Parts: parts}},
				originals, "compaction must retain the complete original in the archive")
		})
	}
}
