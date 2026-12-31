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
	"github.com/stretchr/testify/require"
)

func TestSummarizationIncludesInstructionParts(t *testing.T) {
	type input struct{ part gent.ContentPart }
	type expected struct {
		messages []*gent.ModelMessage
		answer   string
		err      error
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	type partCase struct {
		name string
		part gent.ContentPart
	}
	data, err := gent.DataPart(map[string]any{"currency": "IDR"})
	if !assert.NoError(t, err) {
		return
	}
	dataValue := data.(gent.DataContent)
	image := gent.BinaryContent{MIMEType: "image/png", Data: []byte{1, 2, 3}}
	parts := []partCase{
		{"data value", data}, {"data pointer", &dataValue},
		{"URL value", gent.ImageURLContent{URL: "https://example.com/rules.png", Detail: "high"}},
		{"URL pointer", &gent.ImageURLContent{URL: "https://example.com/policy.png", Detail: "low"}},
		{"image", image},
		{"audio", &gent.BinaryContent{MIMEType: "audio/wav", Data: []byte{4, 5, 6}}},
		{"video", gent.BinaryContent{MIMEType: "video/mp4", Data: []byte{7, 8, 9}}},
		{"document", &gent.BinaryContent{MIMEType: "application/pdf", Data: []byte{10, 11, 12}}},
	}
	cache := &gent.CacheControl{Type: "ephemeral"}
	cached := gent.CachedContent{ContentPart: data, CacheControl: cache}
	parts = append(parts, partCase{"cached value", cached}, partCase{"cached pointer", &cached},
		partCase{"nested cache", gent.CachedContent{
			ContentPart:  &gent.CachedContent{ContentPart: image, CacheControl: cache},
			CacheControl: cache}})
	var cases []testCase
	for _, part := range parts {
		cases = append(cases, testCase{name: part.name, input: input{part.part},
			expected: expected{answer: "Done", messages: []*gent.ModelMessage{
				gent.TextParts(gent.ChatMessageTypeSystem, "Use the current business rules."),
				{Role: gent.ChatMessageTypeSystem, Parts: []gent.ContentPart{part.part}},
				human("Check the order."),
				human("Summarize."),
			}}})
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			codecs := gent.NewCodecRegistry()
			files := tt.Files()
			recorder := &nativeSummaryRecorder{codecs: codecs}
			summary := tt.NewMockModel().AddResponse("Keep the business rules.", 0, 0)
			model := tt.NewMockModel().AddResponse("Done", 0, 0)
			strategy := compaction.NewSummarization("summary").WithPrompt("Summarize.")
			runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
				&gent.Config{
					Runtime: gent.NewRuntime(gent.ModelRegistry{
						gent.DefaultModelId: model, "summary": summary,
					}),
					AttachmentStore: files, Codecs: codecs, Recorder: recorder,
					CompactionTrigger:  alwaysCompact{},
					CompactionStrategy: strategy})
			execCtx, err := runner.NewExecutionContext(context.Background(), test.name)
			if !assert.NoError(t, err) {
				return
			}
			defer execCtx.Release()
			task := gent.NewTask(gent.TextPart("Check the order."))
			task.Instructions = []*gent.ModelMessage{
				gent.TextParts(gent.ChatMessageTypeSystem, "Use the current business rules."),
				{Role: gent.ChatMessageTypeSystem, Parts: []gent.ContentPart{test.input.part}},
			}
			answer, result, err := runner.NewTurn(execCtx, task)
			if !assert.NoError(t, err) || !assert.Len(t, summary.CapturedMessages, 1) {
				return
			}
			expectedParts := func(parts []*gent.ModelMessage, forModel bool) []*gent.ModelMessage {
				messages := make([]*gent.ModelMessage, len(parts))
				for i, message := range parts {
					copy := *message
					copy.Parts = make([]gent.ContentPart, len(message.Parts))
					for j, part := range message.Parts {
						copy.Parts[j] = summaryTestPart(t, part, files.Writes(), forModel)
					}
					messages[i] = &copy
				}
				return messages
			}
			want := test.expected
			want.messages = expectedParts(want.messages, true)
			assert.Equal(t, want, expected{summary.CapturedMessages[0], answer, err})
			assert.Equal(t, &gent.ExecutionResult{Status: gent.ExecutionFinished,
				TurnId: execCtx.TurnId(), TerminationReason: gent.TerminationSuccess,
				Output: []gent.ContentPart{gent.TextPart("Done")}}, result)
			assert.Equal(t, expectedParts(task.Instructions, false), execCtx.Instructions())
			assert.Equal(t, expectedParts(task.Instructions, false),
				recorder.view.Checkpoint.Contexts[0].Instructions)
			assert.Equal(t, expectedParts(task.Instructions, true), model.CapturedMessages[0][:2])
			var saved [][]*gent.ModelMessage
			for _, event := range recorder.view.Activity {
				call, ok := event.Payload.(*gent.BeforeModelCallEvent)
				if ok && call.StreamTopicId == "compaction" {
					saved = append(saved, call.Request.Messages)
				}
			}
			assert.Equal(t, [][]*gent.ModelMessage{expectedParts(test.expected.messages, false)}, saved,
				"the saved request must show the actual instruction content sent to the summarizer")
		})
	}
}

// The model receives the file. The saved request keeps its reference inside the same cache.
func summaryTestPart(t *testing.T, part gent.ContentPart, files []gent.AttachmentRef, forModel bool,
) gent.ContentPart {
	switch value := part.(type) {
	case gent.BinaryContent:
		if forModel {
			return value
		}
		return tt.FileRef(t, files[0].Id, value.MIMEType, value.Data)
	case *gent.BinaryContent:
		return summaryTestPart(t, *value, files, forModel)
	case gent.CachedContent:
		value.ContentPart = summaryTestPart(t, value.ContentPart, files, forModel)
		return value
	case *gent.CachedContent:
		copy := *value
		copy.ContentPart = summaryTestPart(t, value.ContentPart, files, forModel)
		return &copy
	}
	return part
}

// Custom instructions affect only this summary operation. The strategy can replace a
// conflicting system directive without changing the accepted task or the next agent call.
func TestSummaryInstructionOverride(t *testing.T) {
	type input struct{ instructions []*gent.ModelMessage }
	type expected struct {
		prefix []*gent.ModelMessage
		err    string
	}
	type row struct {
		name string
		in   input
		want expected
	}
	caller := gent.TextParts(gent.ChatMessageTypeSystem, "Answer in French.")
	custom := gent.TextParts(gent.ChatMessageTypeSystem, "Summarize in English.")
	for _, tc := range []row{
		{"default", input{}, expected{prefix: []*gent.ModelMessage{caller}}},
		{"no system messages", input{[]*gent.ModelMessage{}}, expected{}},
		{"replacement", input{[]*gent.ModelMessage{custom}},
			expected{prefix: []*gent.ModelMessage{custom}}},
		{"additional user message", input{[]*gent.ModelMessage{human("Override")}},
			expected{prefix: []*gent.ModelMessage{human("Override")}}},
		{"system after user", input{[]*gent.ModelMessage{human("Override"), custom}},
			expected{err: "gent: system message after conversation at position 1"}},
		{"invalid role", input{[]*gent.ModelMessage{{Role: gent.ChatMessageTypeTool}}},
			expected{err: `gent: summary message 0: invalid summary instruction role "tool"`}},
		{"keyed instruction", input{[]*gent.ModelMessage{
			gent.TextParts(gent.ChatMessageTypeSystem, "Hello").WithContextKey("key"),
		}}, expected{err: "gent: summary message 0: summary instructions cannot have a context key"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			question := human("Read it.")
			agent := tt.NewMockModel().AddResponse("Oui.", 0, 0)
			summary := tt.NewMockModel().AddResponse("Reviewed.", 0, 0)
			const prompt = "Keep 100% of the references."
			strategy := policyFunc(func(ctx context.Context, s *gent.CompactionSession) (
				*gent.CompactionPlan, error,
			) {
				messages, err := s.SummaryMessages(s.Task)
				require.NoError(t, err)
				require.Len(t, messages, 2)
				if tc.in.instructions != nil {
					body, err := s.Remove(messages, messages[0])
					require.NoError(t, err)
					var prefix gent.Messages
					for _, msg := range tc.in.instructions {
						prefix = append(prefix, s.Message(msg))
					}
					messages = append(prefix, body...)
				}
				messages = append(messages, s.Message(human(prompt)))
				result, err := s.Summarize(ctx, messages, &gent.SummaryOptions{ModelId: "summary"})
				if tc.want.err != "" {
					assert.EqualError(t, err, tc.want.err)
					assert.Nil(t, result)
					return s.Compose(s.Task)
				}
				require.NoError(t, err)
				return s.Compose(s.Task, result)
			})
			runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
				&gent.Config{
					Runtime: gent.NewRuntime(gent.ModelRegistry{gent.DefaultModelId: agent,
						"summary": summary}),
					CompactionTrigger: eachTurn{}, CompactionStrategy: strategy,
				})
			task := &gent.Task{Instructions: []*gent.ModelMessage{caller},
				Messages: []*gent.ModelMessage{question}}
			answer, _, err := runner.Run(t.Context(), tc.name, task)
			require.NoError(t, err)
			assert.Equal(t, "Oui.", answer)
			main := []*gent.ModelMessage{caller, question}
			if tc.want.err == "" {
				want := append(tc.want.prefix, question, human(prompt))
				assert.Equal(t, [][]*gent.ModelMessage{want}, summary.CapturedMessages)
				main = append(main, human(summaryIntro+`<prior_work_summary>
Reviewed.
</prior_work_summary>`))
			} else {
				assert.Zero(t, summary.CallCount())
			}
			assert.Equal(t, [][]*gent.ModelMessage{main}, agent.CapturedMessages)
		})
	}
}

// The same words can be a real request and an instruction for the summarizer.
// Only history selected in the final list can become a source of the saved summary.
func TestCanonicalSummaryRequestAndArchive(t *testing.T) {
	type input struct {
		edit bool
	}
	type expected struct {
		request []*gent.ModelMessage
		sources []int
		err     error
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	caller := gent.TextParts(gent.ChatMessageTypeSystem, "Answer in French.")
	custom := gent.TextParts(gent.ChatMessageTypeSystem, "Use English for this handoff.")
	first, second := human("Find rooms."), human("Check the budget.")
	for _, tc := range []testCase{
		{"no implicit prompt", input{}, expected{[]*gent.ModelMessage{caller, first, second},
			[]int{0, 1}, nil}},
		{"edits and identical text", input{true}, expected{[]*gent.ModelMessage{
			custom, human("Consider these facts."), second, human("Keep IDs."), first, second,
		}, []int{1}, nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			codecs := gent.NewCodecRegistry()
			recorder := &nativeSummaryRecorder{codecs: codecs}
			model := tt.NewMockModel().AddResponse("Done.", 3, 1)
			summary := tt.NewMockModel().AddResponse("S1", 5, 1)
			task := &gent.Task{Instructions: []*gent.ModelMessage{caller},
				Messages: []*gent.ModelMessage{first, second}}
			strategy := policyFunc(func(ctx context.Context, s *gent.CompactionSession) (
				*gent.CompactionPlan, error,
			) {
				original, err := s.SummaryMessages(s.Active)
				require.NoError(t, err)
				require.Len(t, original, 3)
				request := original
				if tc.in.edit {
					omission, err := s.Retain(original[1:],
						&gent.RetentionPolicy{MaxBytes: 1, Marker: "!"})
					require.NoError(t, err)
					assert.Equal(t, []string{"!"}, messageText(omission))
					_, err = s.Compose(omission)
					assert.EqualError(t, err, "gent: summary request message cannot enter history")
					_, err = s.Remove(gent.Messages{original[0], original[0]})
					assert.EqualError(t, err, "gent: duplicate instruction at positions 0 and 1")
					request, err = s.Replace(request, original[0], custom.Parts...)
					require.NoError(t, err)
					_, err = s.Remove(request, original[0])
					assert.EqualError(t, err, "gent: conflicting versions of a summary instruction")
					request, err = s.Remove(request, original[1])
					require.NoError(t, err)
					request, err = s.InsertBefore(request, original[2],
						gent.TextPart("Consider these facts."))
					require.NoError(t, err)
					request, err = s.InsertAfter(request, original[2], gent.TextPart("Keep IDs."))
					require.NoError(t, err)
					request = append(request, s.Message(first), s.Message(second))
					assert.Equal(t, []string{"Answer in French.", "Find rooms.", "Check the budget."},
						messageText(original))
					overwrite(original)
				}
				result, err := s.Summarize(ctx, request, &gent.SummaryOptions{ModelId: "summary"})
				if err != nil {
					return nil, err
				}
				overwrite(request)
				return s.Compose(s.Task, result)
			})
			runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
				&gent.Config{
					Runtime: gent.NewRuntime(gent.ModelRegistry{gent.DefaultModelId: model,
						"summary": summary}),
					Recorder: recorder, Codecs: codecs,
					CompactionTrigger: eachTurn{}, CompactionStrategy: strategy,
				})
			answer, _, err := runner.Run(t.Context(), tc.name, task)
			require.Equal(t, tc.want.err, err)
			assert.Equal(t, "Done.", answer)
			assert.Equal(t, [][]*gent.ModelMessage{tc.want.request}, summary.CapturedMessages)
			assert.Equal(t, [][]*gent.ModelMessage{{caller, first, second, human(summaryText(1))}},
				model.CapturedMessages)
			var saved [][]*gent.ModelMessage
			for _, event := range recorder.view.Activity {
				call, ok := event.Payload.(*gent.BeforeModelCallEvent)
				if ok && call.StreamTopicId == "compaction" {
					saved = append(saved, call.Request.Messages)
				}
			}
			assert.Equal(t, [][]*gent.ModelMessage{tc.want.request}, saved)
			history := recorder.view.History.Entries
			var kinds []gent.HistoryEntryKind
			for _, entry := range history {
				kinds = append(kinds, entry.Kind)
			}
			require.Equal(t, []gent.HistoryEntryKind{gent.HistoryMessages, gent.HistoryMessages,
				gent.HistorySummary, gent.HistoryCompaction, gent.HistoryMessages}, kinds)
			var ids []gent.EntryId
			for _, index := range tc.want.sources {
				ids = append(ids, history[index].Id)
			}
			assert.Equal(t, ids, history[2].Replaces)
		})
	}
}
