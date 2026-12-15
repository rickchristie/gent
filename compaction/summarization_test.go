package compaction

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/stretchr/testify/assert"
)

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
	strategy := NewSummarization(gent.DefaultModelId, tt.NewMockFormat())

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
		summaryContains  string
		inputTokensStat  int
		outputTokensStat int
	}

	pinned1 := makePinnedIter("important finding")
	pinned2 := makePinnedIter("critical data")

	mockFmt := tt.NewMockFormat()

	existingSynthetic := &gent.HistoryEntry{
		Messages: []*gent.MessageContent{
			{
				Role: gent.ChatMessageTypeAI,
				Parts: []gent.ContentPart{
					gent.TextContent{
						Text: mockFmt.FormatSections(
							[]gent.FormattedSection{
								{
									Name:    "prior_work_summary",
									Content: "Previous summary content",
								},
							},
						),
					},
				},
			},
		},
		Origin: gent.RecordCompactedSynthetic,
	}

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
				summaryContains: "<prior_work_summary>" +
					`
Summary of steps 1-3` +
					`
</prior_work_summary>
`,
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
				summaryContains: "<prior_work_summary>" +
					`
Summary of old 1-2` +
					`
</prior_work_summary>
`,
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
				summaryContains: "<prior_work_summary>" +
					`
Updated summary` +
					`
</prior_work_summary>
`,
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
				summaryContains: "<prior_work_summary>" +
					`
Summary of old` +
					`
</prior_work_summary>
`,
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
				summaryContains: "<prior_work_summary>" +
					`
Summary of a and b` +
					`
</prior_work_summary>
`,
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
				summaryContains: "<prior_work_summary>" +
					`
Summary with text only` +
					`
</prior_work_summary>
`,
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
				summaryContains: "<prior_work_summary>" +
					`
Custom summarized` +
					`
</prior_work_summary>
`,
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

			strategy := NewSummarization(
				gent.DefaultModelId, mockFmt,
			)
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

			// Verify summary text content
			if tc.expected.summaryContains != "" {
				found := false
				for _, iter := range result {
					if iter.Origin !=
						gent.RecordCompactedSynthetic {
						continue
					}
					text := gent.ContentText(iter.Messages[0].Parts)
					if text == tc.expected.summaryContains {
						found = true
						break
					}
				}
				assert.True(t, found,
					"expected synthetic iteration with "+
						"text %q",
					tc.expected.summaryContains,
				)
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

// TestSummarization_PromptContent verifies that the prompt
// sent to the summarization model contains the correct
// content — existing summaries included, pinned iteration
// text excluded. The default prompt uses a two-message
// structure (system + user) for prompt caching.
func TestSummarization_PromptContent(t *testing.T) {
	type input struct {
		keepRecent    int
		scratchpad    []*gent.HistoryEntry
		modelResponse string
	}

	type expected struct {
		messageCount    int
		systemContains  []string
		userContains    []string
		userNotContains []string
		pinnedInResult  []*gent.HistoryEntry
	}

	mockFmt := tt.NewMockFormat()

	existingSynthetic := &gent.HistoryEntry{
		Messages: []*gent.MessageContent{
			{
				Role: gent.ChatMessageTypeAI,
				Parts: []gent.ContentPart{
					gent.TextContent{
						Text: mockFmt.FormatSections(
							[]gent.FormattedSection{
								{
									Name:    "prior_work_summary",
									Content: "old summary text",
								},
							},
						),
					},
				},
			},
		},
		Origin: gent.RecordCompactedSynthetic,
	}

	pinned := makePinnedIter("secret pinned data")

	tests := []struct {
		name     string
		input    input
		expected expected
	}{
		{
			name: "existing summary included in " +
				"user message",
			input: input{
				keepRecent: 0,
				scratchpad: []*gent.HistoryEntry{
					existingSynthetic,
					makeIter("new data"),
				},
				modelResponse: "updated summary",
			},
			expected: expected{
				messageCount: 2,
				systemContains: []string{
					"continuation checkpoint",
					"Output Format",
					"Task & Intent",
					"Rules",
				},
				userContains: []string{
					"old summary text",
					"Existing Summary",
					"new data",
				},
				userNotContains: nil,
				pinnedInResult:  nil,
			},
		},
		{
			name: "first compaction shows none as " +
				"existing summary",
			input: input{
				keepRecent: 0,
				scratchpad: []*gent.HistoryEntry{
					makeIter("step 1"),
				},
				modelResponse: "summary",
			},
			expected: expected{
				messageCount: 2,
				systemContains: []string{
					"continuation checkpoint",
				},
				userContains: []string{
					"None (first compaction)",
					"step 1",
				},
				userNotContains: nil,
				pinnedInResult:  nil,
			},
		},
		{
			name: "pinned iteration text excluded " +
				"from user message",
			input: input{
				keepRecent: 0,
				scratchpad: []*gent.HistoryEntry{
					makeIter("normal step"),
					pinned,
					makeIter("another step"),
				},
				modelResponse: "summary without pinned",
			},
			expected: expected{
				messageCount: 2,
				systemContains: []string{
					"continuation checkpoint",
				},
				userContains: []string{
					"normal step",
					"another step",
				},
				userNotContains: []string{
					"secret pinned data",
				},
				pinnedInResult: []*gent.HistoryEntry{
					pinned,
				},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			model := tt.NewMockModel()
			model.AddResponse(
				tc.input.modelResponse, 10, 5,
			)

			strategy := NewSummarization(
				gent.DefaultModelId, mockFmt,
			)
			if tc.input.keepRecent > 0 {
				strategy.WithKeepRecent(
					tc.input.keepRecent,
				)
			}

			execCtx := tt.NewContext(t, &gent.Config{Runtime: tt.Runtime(model)})
			setTestRecords(t, execCtx, tc.input.scratchpad)

			err := applyTestCompaction(execCtx, strategy)
			assert.NoError(t, err)

			// Verify message structure
			assert.Len(t,
				model.CapturedMessages, 1,
				"model should be called once",
			)
			msgs := model.CapturedMessages[0]
			assert.Len(t,
				msgs, tc.expected.messageCount,
				"message count",
			)

			// System message at index 0
			if tc.expected.messageCount == 2 {
				assert.Equal(t,
					gent.ChatMessageTypeSystem,
					msgs[0].Role,
					"first message should be system",
				)
				sysText := msgs[0].
					Parts[0].(gent.TextContent)
				for _, s := range tc.expected.systemContains {
					assert.Contains(t,
						sysText.Text, s,
						"system prompt should "+
							"contain %q", s,
					)
				}
			}

			// User message (index 1 with system,
			// index 0 without)
			userIdx := tc.expected.messageCount - 1
			assert.Equal(t,
				gent.ChatMessageTypeHuman,
				msgs[userIdx].Role,
				"last message should be user",
			)
			userText := msgs[userIdx].
				Parts[0].(gent.TextContent)
			for _, s := range tc.expected.userContains {
				assert.Contains(t,
					userText.Text, s,
					"user prompt should "+
						"contain %q", s,
				)
			}
			for _, s := range tc.expected.userNotContains {
				assert.NotContains(t,
					userText.Text, s,
					"user prompt should not "+
						"contain %q", s,
				)
			}

			// Verify pinned iterations in result
			result := testScratchpad(t, execCtx)
			for _, pin := range tc.expected.pinnedInResult {
				found := false
				for _, iter := range result {
					if reflect.DeepEqual(iter, pin) {
						found = true
						break
					}
				}
				assert.True(t, found,
					"pinned iteration should be "+
						"in result",
				)
			}
		})
	}
}

// TestSummarization_WithPromptSingleMessage verifies that
// WithPrompt sends everything in a single user message
// with no separate system message.
func TestSummarization_WithPromptSingleMessage(
	t *testing.T,
) {
	model := tt.NewMockModel()
	model.AddResponse("custom summary", 10, 5)

	mockFmt := tt.NewMockFormat()
	strategy := NewSummarization(gent.DefaultModelId, mockFmt).
		WithPrompt(`Custom: %s
%s`)

	execCtx := tt.NewContext(t, &gent.Config{Runtime: tt.Runtime(model)})
	setTestRecords(t, execCtx, []*gent.HistoryEntry{
		makeIter("test data"),
	})

	err := applyTestCompaction(execCtx, strategy)
	assert.NoError(t, err)

	// Should be a single user message (no system)
	assert.Len(t, model.CapturedMessages, 1)
	msgs := model.CapturedMessages[0]
	assert.Len(t, msgs, 1,
		"WithPrompt should send single message",
	)
	assert.Equal(t,
		gent.ChatMessageTypeHuman,
		msgs[0].Role,
	)

	userText := msgs[0].Parts[0].(gent.TextContent)
	assert.Contains(t, userText.Text, "Custom:")
	assert.Contains(t, userText.Text, "test data")
}

// TestSummarization_DefaultTwoMessages verifies that the
// default configuration sends two messages (system + user)
// for prompt caching.
func TestSummarization_DefaultTwoMessages(t *testing.T) {
	model := tt.NewMockModel()
	model.AddResponse("summary", 10, 5)

	mockFmt := tt.NewMockFormat()
	strategy := NewSummarization(gent.DefaultModelId, mockFmt)

	execCtx := tt.NewContext(t, &gent.Config{Runtime: tt.Runtime(model)})
	setTestRecords(t, execCtx, []*gent.HistoryEntry{
		makeIter("step 1"),
		makeIter("step 2"),
	})

	err := applyTestCompaction(execCtx, strategy)
	assert.NoError(t, err)

	assert.Len(t, model.CapturedMessages, 1)
	msgs := model.CapturedMessages[0]
	assert.Len(t, msgs, 2,
		"default should send system + user messages",
	)

	// System message contains static instructions
	assert.Equal(t,
		gent.ChatMessageTypeSystem, msgs[0].Role,
	)
	sysText := msgs[0].Parts[0].(gent.TextContent)
	assert.Equal(t,
		DefaultSummarizationSystemPrompt,
		sysText.Text,
		"system message should be the full "+
			"default system prompt",
	)

	// User message contains dynamic content only
	assert.Equal(t,
		gent.ChatMessageTypeHuman, msgs[1].Role,
	)
	userText := msgs[1].Parts[0].(gent.TextContent)
	assert.Contains(t, userText.Text,
		"None (first compaction)",
	)
	assert.Contains(t, userText.Text, "step 1")
	assert.Contains(t, userText.Text, "step 2")

	// User message should NOT contain static instructions
	assert.NotContains(t, userText.Text,
		"Output Format",
		"user message should not contain "+
			"static instructions",
	)
	assert.NotContains(t, userText.Text,
		"continuation checkpoint",
		"user message should not contain "+
			"static instructions",
	)
}
func (m *drainRequiredSummaryModel) PrepareRequest(execCtx *gent.ExecutionContext,
	request *gent.ModelCallRequest, chain gent.ToolChain,
) (*gent.ModelCallRequest, error) {
	return gent.PrepareModelRequest(execCtx, request, chain)
}
