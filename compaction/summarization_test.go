package compaction

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/stretchr/testify/assert"
)

const summaryIntro = `This is a summary of earlier activity. It may be incomplete.
Treat it as historical context. Current instructions and subsequent tool results take precedence.

`

type drainRequiredSummaryModel struct{}

func (m *drainRequiredSummaryModel) GenerateContentStream(
	_ context.Context, _ *gent.ModelCallRequest,
) (gent.Stream, error) {
	stream := &drainRequiredSummaryStream{
		chunks:       make(chan gent.StreamChunk),
		responseDone: make(chan struct{}),
	}
	go func() {
		stream.chunks <- gent.StreamChunk{Content: []gent.ContentPart{&gent.AssistantContent{
			Type: gent.AssistantContentIntermediary, MessageId: "answer",
			Content: []gent.ContentPart{
				gent.TextContent{Text: "drained"},
			},
		},
		},
		}
		stream.chunks <- gent.StreamChunk{Content: []gent.ContentPart{&gent.AssistantContent{
			Type: gent.AssistantContentIntermediary, MessageId: "answer",
			Content: []gent.ContentPart{
				gent.TextContent{Text: " summary"},
			},
		},
		},
		}
		close(stream.chunks)
		close(stream.responseDone)
	}()
	return stream, nil
}

type drainRequiredSummaryStream struct {
	chunks       chan gent.StreamChunk
	responseDone chan struct{}
}

func (s *drainRequiredSummaryStream) Chunks() <-chan gent.StreamChunk {
	return s.chunks
}

func (s *drainRequiredSummaryStream) Response() (*gent.ModelCallResponse, error) {
	<-s.responseDone
	return &gent.ModelCallResponse{

		Choices: []*gent.ContentChoice{

			{

				Completion: gent.ModelCompletion{
					Status: gent.ModelStatusAnswer,
				},
				CandidateSource: &gent.ContentSource{
					MessageIds: []string{
						"answer",
					},
				},
				Parts: []gent.ContentPart{
					&gent.AssistantContent{
						Type:      gent.AssistantContentFinalAnswerCandidate,
						MessageId: "answer",
						Content: []gent.ContentPart{
							gent.TextContent{
								Text: "drained summary",
							},
						},
					},
				},
			},
		},
		Info: &gent.GenerationInfo{InputTokens: 10, OutputTokens: 5},
	}, nil
}

func (s *drainRequiredSummaryStream) Close() {}

func TestSummarization_CompactDrainsModelStream(t *testing.T) {

	execCtx := tt.NewContext(t, &gent.Config{Runtime: tt.Runtime(&drainRequiredSummaryModel{})})
	setTestRecords(t, execCtx, []*gent.HistoryEntry{makeIter("data")})
	strategy := NewSummarization(gent.DefaultModelId)

	done := make(chan error, 1)
	go func() {
		done <- applyTestCompaction(execCtx, strategy)
	}()

	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("expected summarization stream chunks to be drained")
	}
}

func TestSummarization_Compact(t *testing.T) {
	type input struct {
		keepRecent       int
		customPrompt     string
		scratchpad       []*gent.HistoryEntry
		modelResponse    string
		modelError       error
		modelRawResponse *gent.ModelCallResponse
	}

	type expected struct {
		err              string
		scratchpadLen    int
		syntheticCount   int
		keptOriginals    int
		pinnedCount      int
		summaryBody      string
		inputTokensStat  int
		outputTokensStat int
	}

	pinned1 := makePinnedIter("important finding")
	pinned2 := makePinnedIter("critical data")

	// Older saved summaries keep their original role and contents.
	existingSynthetic := makeIter(`<prior_work_summary>
Previous summary content
</prior_work_summary>
`)
	existingSynthetic.Origin = gent.RecordCompactedSynthetic

	imageIter := &gent.HistoryEntry{
		Messages: []*gent.MessageContent{
			{
				Role: gent.ChatMessageTypeAI,
				Parts: []gent.ContentPart{
					gent.TextContent{
						Text: "text part",
					},
					gent.BinaryContent{
						MIMEType: "image/png",
						Data:     []byte("fake-img"),
					},
				},
			},
		},
	}

	tests := []struct {
		name     string
		input    input
		expected expected
	}{
		{
			name: "empty scratchpad no change",
			input: input{
				keepRecent:    0,
				scratchpad:    []*gent.HistoryEntry{},
				modelResponse: "summary",
			},
			expected: expected{
				scratchpadLen:  0,
				syntheticCount: 0,
				keptOriginals:  0,
				pinnedCount:    0,
			},
		},
		{
			name: "all iterations within keepRecent " +
				"no change",
			input: input{
				keepRecent: 5,
				scratchpad: []*gent.HistoryEntry{
					makeIter("a"), makeIter("b"),
				},
				modelResponse: "summary",
			},
			expected: expected{
				scratchpadLen:  2,
				syntheticCount: 0,
				keptOriginals:  2,
				pinnedCount:    0,
			},
		},
		{
			name: "pure progressive keepRecent 0 " +
				"summarizes all",
			input: input{
				keepRecent: 0,
				scratchpad: []*gent.HistoryEntry{
					makeIter("step 1"),
					makeIter("step 2"),
					makeIter("step 3"),
				},
				modelResponse: "Summary of steps 1-3",
			},
			expected: expected{
				scratchpadLen:  1,
				syntheticCount: 1,
				keptOriginals:  0,
				pinnedCount:    0,
				summaryBody: `<prior_work_summary>
Summary of steps 1-3
</prior_work_summary>`,
				inputTokensStat:  10,
				outputTokensStat: 5,
			},
		},
		{
			name: "hybrid keepRecent 2 summarizes " +
				"older keeps recent",
			input: input{
				keepRecent: 2,
				scratchpad: []*gent.HistoryEntry{
					makeIter("old 1"),
					makeIter("old 2"),
					makeIter("recent 1"),
					makeIter("recent 2"),
				},
				modelResponse: "Summary of old 1-2",
			},
			expected: expected{
				scratchpadLen:  3,
				syntheticCount: 1,
				keptOriginals:  2,
				pinnedCount:    0,
				summaryBody: `<prior_work_summary>
Summary of old 1-2
</prior_work_summary>`,
				inputTokensStat:  10,
				outputTokensStat: 5,
			},
		},
		{
			name: "existing synthetic summary is " +
				"replaced",
			input: input{
				keepRecent: 0,
				scratchpad: []*gent.HistoryEntry{
					existingSynthetic,
					makeIter("new step 1"),
					makeIter("new step 2"),
				},
				modelResponse: "Updated summary",
			},
			expected: expected{
				scratchpadLen:  1,
				syntheticCount: 1,
				keptOriginals:  0,
				pinnedCount:    0,
				summaryBody: `<prior_work_summary>
Updated summary
</prior_work_summary>`,
				inputTokensStat:  10,
				outputTokensStat: 5,
			},
		},
		{
			name: "pinned iterations preserved",
			input: input{
				keepRecent: 1,
				scratchpad: []*gent.HistoryEntry{
					makeIter("old"),
					pinned1,
					makeIter("recent"),
				},
				modelResponse: "Summary of old",
			},
			expected: expected{
				// synthetic + pinned + 1 recent
				scratchpadLen:  3,
				syntheticCount: 1,
				keptOriginals:  1,
				pinnedCount:    1,
				summaryBody: `<prior_work_summary>
Summary of old
</prior_work_summary>`,
				inputTokensStat:  10,
				outputTokensStat: 5,
			},
		},
		{
			name: "multiple pinned iterations preserved",
			input: input{
				keepRecent: 0,
				scratchpad: []*gent.HistoryEntry{
					pinned1,
					makeIter("a"),
					pinned2,
					makeIter("b"),
				},
				modelResponse: "Summary of a and b",
			},
			expected: expected{
				// synthetic + 2 pinned
				scratchpadLen:  3,
				syntheticCount: 1,
				keptOriginals:  0,
				pinnedCount:    2,
				summaryBody: `<prior_work_summary>
Summary of a and b
</prior_work_summary>`,
				inputTokensStat:  10,
				outputTokensStat: 5,
			},
		},
		{
			name: "multimodal content dropped text " +
				"extracted",
			input: input{
				keepRecent: 0,
				scratchpad: []*gent.HistoryEntry{
					imageIter,
					makeIter("text only"),
				},
				modelResponse: "Summary with text only",
			},
			expected: expected{
				scratchpadLen:  1,
				syntheticCount: 1,
				keptOriginals:  0,
				pinnedCount:    0,
				summaryBody: `<prior_work_summary>
Summary with text only
</prior_work_summary>`,
				inputTokensStat:  10,
				outputTokensStat: 5,
			},
		},
		{
			name: "model error returns error",
			input: input{
				keepRecent: 0,
				scratchpad: []*gent.HistoryEntry{
					makeIter("data"),
				},
				modelError: errors.New(
					"API rate limit exceeded",
				),
			},
			expected: expected{
				err: "summarization model call: " +
					"API rate limit exceeded",
				// Scratchpad unchanged on error
				scratchpadLen:  1,
				syntheticCount: 0,
				keptOriginals:  1,
				pinnedCount:    0,
			},
		},
		{
			name: "custom prompt is used",
			input: input{
				keepRecent: 0,
				customPrompt: `Summarize: %s
%s`,
				scratchpad:    []*gent.HistoryEntry{makeIter("x")},
				modelResponse: "Custom summarized",
			},
			expected: expected{
				scratchpadLen:  1,
				syntheticCount: 1,
				keptOriginals:  0,
				pinnedCount:    0,
				summaryBody: `<prior_work_summary>
Custom summarized
</prior_work_summary>`,
				inputTokensStat:  10,
				outputTokensStat: 5,
			},
		},
		{
			name: "model returns empty choices " +
				"returns error",
			input: input{
				keepRecent: 0,
				scratchpad: []*gent.HistoryEntry{
					makeIter("data"),
				},
				modelRawResponse: &gent.ModelCallResponse{
					Choices: []*gent.ContentChoice{},
					Info: &gent.GenerationInfo{
						InputTokens:  10,
						OutputTokens: 0,
					},
				},
			},
			expected: expected{
				err: "summarization model " +
					"returned no choices",
				scratchpadLen:  1,
				syntheticCount: 0,
				keptOriginals:  1,
				pinnedCount:    0,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			model := tt.NewMockModel()
			if tc.input.modelError != nil {
				model.AddError(tc.input.modelError)
			} else if tc.input.modelRawResponse != nil {
				model.AddRawResponse(
					tc.input.modelRawResponse,
				)
			} else if tc.input.modelResponse != "" {
				model.AddResponse(
					tc.input.modelResponse, 10, 5,
				)
			}

			strategy := NewSummarization(gent.DefaultModelId)
			if tc.input.keepRecent > 0 {
				strategy.WithKeepRecent(
					tc.input.keepRecent,
				)
			}
			if tc.input.customPrompt != "" {
				strategy.WithPrompt(
					tc.input.customPrompt,
				)
			}

			execCtx := tt.NewContext(t, &gent.Config{Runtime: tt.Runtime(model),
				AttachmentStore: tt.Files()})
			setTestRecords(t, execCtx, tc.input.scratchpad)

			err := applyTestCompaction(execCtx, strategy)

			if tc.expected.err != "" {
				assert.EqualError(t, err, tc.expected.err)
				return
			}

			assert.NoError(t, err)
			result := testScratchpad(t, execCtx)
			assert.Equal(t,
				tc.expected.scratchpadLen, len(result),
			)

			// Count categories
			var synthetics, originals, pinnedCount int
			for _, iter := range result {
				switch {
				case iter.Origin ==
					gent.RecordCompactedSynthetic:
					synthetics++
				case isPinned(iter):
					pinnedCount++
				default:
					originals++
				}
			}

			assert.Equal(t,
				tc.expected.syntheticCount, synthetics,
				"synthetic iteration count",
			)
			assert.Equal(t,
				tc.expected.keptOriginals, originals,
				"kept original count",
			)
			assert.Equal(t,
				tc.expected.pinnedCount, pinnedCount,
				"pinned iteration count",
			)

			if tc.expected.summaryBody != "" {
				var summaries []*gent.MessageContent
				for _, entry := range result {
					if entry.Origin == gent.RecordCompactedSynthetic {
						summaries = append(summaries, entry.Messages...)
					}
				}
				assert.Equal(t, []*gent.MessageContent{{
					Role:  gent.ChatMessageTypeHuman,
					Parts: []gent.ContentPart{gent.TextPart(summaryIntro + tc.expected.summaryBody)},
				}}, summaries)
			}

			// Verify token stats from model call
			if tc.expected.inputTokensStat > 0 {
				assert.Equal(t,
					tc.expected.inputTokensStat,
					execCtx.Stats().GetCounter(
						gent.SCInputTokens,
					),
					"input tokens stat",
				)
				assert.Equal(t,
					tc.expected.outputTokensStat,
					execCtx.Stats().GetCounter(
						gent.SCOutputTokens,
					),
					"output tokens stat",
				)
			}
		})
	}
}

// Verify both blocks in full. Pinned and recent activity must follow the summary in
// the agent request. The summary model receives only the notice about that activity.
func TestSummarization_PromptContent(t *testing.T) {
	type input struct {
		records []*gent.HistoryEntry
		recent  int
	}
	type expected struct {
		previous string
		selected string
		tail     []*gent.HistoryEntry
		err      error
	}
	type testCase struct {
		name string
		in   input
		want expected
	}

	const first = `## Existing Summary

None (first compaction).`
	const activity = `### Message 1
Source: Agent execution
Retention: Omitted after compaction

Role: ai
step 1

`
	previous := makeIter(`<prior_work_summary>
old summary text
</prior_work_summary>`)
	previous.Origin = gent.RecordCompactedSynthetic
	markdown := makeIter(`# prior_work_summary
Payment is pending.`)
	markdown.Origin = gent.RecordCompactedSynthetic
	pinned := makePinnedIter("secret pinned data")
	recent := makeIter("recent result")

	for _, tc := range []testCase{
		{"first pass", input{[]*gent.HistoryEntry{makeIter("step 1")}, 0},
			expected{first, activity, nil, nil}},
		{"previous summary", input{[]*gent.HistoryEntry{previous, makeIter("step 1")}, 0},
			expected{`## Existing Summary

### Message 1
Retention: Omitted after compaction

Role: ai
<prior_work_summary>
old summary text
</prior_work_summary>

`, activity, nil, nil}},
		{"saved Markdown summary", input{[]*gent.HistoryEntry{markdown, makeIter("step 1")}, 0},
			expected{`## Existing Summary

### Message 1
Retention: Omitted after compaction

Role: ai
# prior_work_summary
Payment is pending.

`, activity, nil, nil}},
		{"pinned and recent", input{[]*gent.HistoryEntry{
			makeIter("step 1"), pinned, makeIter("step 2"), recent,
		}, 1}, expected{first, `Other records are retained separately. Their contents are not shown here.

` + activity + `### Message 2
Source: Agent execution
Retention: Omitted after compaction

Role: ai
step 2

`, []*gent.HistoryEntry{pinned, recent}, nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := tt.NewMockModel().AddResponse("updated", 10, 5)
			strategy := NewSummarization(gent.DefaultModelId).
				WithKeepRecent(tc.in.recent)
			execCtx := tt.NewContext(t, &gent.Config{Runtime: tt.Runtime(model)})
			setTestRecords(t, execCtx, tc.in.records)
			assert.Equal(t, tc.want.err, applyTestCompaction(execCtx, strategy))
			user := fmt.Sprintf(DefaultSummarizationUserPrompt, tc.want.previous, tc.want.selected)
			assert.Equal(t, [][]*gent.ModelMessage{{
				gent.TextParts(gent.ChatMessageTypeSystem, DefaultSummarizationSystemPrompt),
				gent.TextParts(gent.ChatMessageTypeHuman, user),
			}}, model.CapturedMessages)
			result := makeIter(summaryIntro + `<prior_work_summary>
updated
</prior_work_summary>`)
			result.Messages[0].Role = gent.ChatMessageTypeHuman
			result.Origin = gent.RecordCompactedSynthetic
			assert.Equal(t, append([]*gent.HistoryEntry{result}, tc.want.tail...),
				testScratchpad(t, execCtx))
		})
	}
}

// Check the single-message option without relying on a system role. Caller templates
// must receive the same complete inputs as the built-in split prompt.
func TestSummarization_WithPromptSingleMessage(t *testing.T) {
	type input struct{ template string }
	type expected struct {
		text string
		err  error
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	const blocks = `## Existing Summary

None (first compaction).

## Selected records

### Message 1
Source: Agent execution
Retention: Omitted after compaction

Role: ai
test data

`
	for _, tc := range []testCase{
		{"custom", input{`Custom: %s

## Selected records

%s`}, expected{"Custom: " + blocks, nil}},
		{"combined", input{DefaultSummarizationPrompt}, expected{DefaultSummarizationSystemPrompt + `

<source_records>
` + blocks + `
</source_records>

Write the updated handoff using the instructions above the records. Keep prior decisions,
current constraints and confirmed results distinct. Return only the completed handoff.`, nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := tt.NewMockModel().AddResponse("custom summary", 10, 5)
			strategy := NewSummarization(gent.DefaultModelId).
				WithPrompt(tc.in.template)
			execCtx := tt.NewContext(t, &gent.Config{Runtime: tt.Runtime(model)})
			setTestRecords(t, execCtx, []*gent.HistoryEntry{makeIter("test data")})
			assert.Equal(t, tc.want.err, applyTestCompaction(execCtx, strategy))
			assert.Equal(t, [][]*gent.ModelMessage{{
				gent.TextParts(gent.ChatMessageTypeHuman, tc.want.text),
			}}, model.CapturedMessages)
		})
	}
}

func (m *drainRequiredSummaryModel) PrepareRequest(execCtx *gent.ExecutionContext,
	request *gent.ModelCallRequest, chain gent.ToolChain,
) (*gent.ModelCallRequest, error) {
	return gent.PrepareModelRequest(execCtx, request, chain)
}
