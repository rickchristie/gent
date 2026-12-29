package compaction_test

import (
	"fmt"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/compaction"
	core "github.com/rickchristie/gent/internal/core"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The fixed introduction and section alone must never replace the selected history.
func TestSummaryRequiresModelAndContent(t *testing.T) {
	type input struct{ role string }
	type mocks struct{ reply string }
	type expected struct {
		calls int
		err   string
	}
	type testCase struct {
		name string
		in   input
		mock mocks
		want expected
	}
	for _, tc := range []testCase{
		{"missing model", input{""}, mocks{"Paid."},
			expected{0, "gent: summary requires a model role"}},
		{"blank answer", input{gent.DefaultModelId}, mocks{"  "},
			expected{1, "summarization model returned no summary text"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := tt.NewMockModel().AddResponse(tc.mock.reply, 10, 5)
			execCtx := tt.NewContext(t, &gent.Config{Runtime: tt.Runtime(model)})
			defer execCtx.Release()
			entry := &gent.HistoryEntry{Messages: []*gent.MessageContent{{
				Role:  gent.ChatMessageTypeHuman,
				Parts: []gent.ContentPart{gent.TextPart("Check payment.")},
			}}}
			require.NoError(t, execCtx.AppendRecord(entry, true))
			before := execCtx.ContextDraft()
			update, err := core.ProposeCompaction(execCtx, compaction.NewSummarization(tc.in.role))
			assert.EqualError(t, err, tc.want.err)
			assert.Len(t, model.CapturedRequests, tc.want.calls)
			assert.Nil(t, update)
			assert.Equal(t, before, execCtx.ContextDraft())
		})
	}
}

func TestSummarization_RequiresCompletedSummary(t *testing.T) {
	type input struct{ choice *gent.ContentChoice }
	type expected struct {
		summary      string
		err          string
		modelFailure bool
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	cases := []testCase{

		{
			"completed summary",
			input{
				&gent.ContentChoice{

					Completion: gent.ModelCompletion{

						Status:         gent.ModelStatusAnswer,
						ProviderReason: "stop",
					},
					CandidateSource: &gent.ContentSource{
						MessageIds: []string{
							"answer",
						},
					},
					Parts: []gent.ContentPart{
						&gent.AssistantContent{

							Type:      gent.AssistantContentReasoning,
							MessageId: "reason",
							Content:   []gent.ContentPart{gent.TextContent{Text: "Check payment."}},
						},
						&gent.AssistantContent{
							Type: gent.AssistantContentFinalAnswerCandidate, MessageId: "answer",
							Content: []gent.ContentPart{gent.TextContent{Text: "The order is paid."}},
						},
					},
				},
			},
			expected{summary: `<prior_work_summary>
The order is paid.
</prior_work_summary>`},
		},
		{
			"custom adapter without stop reason",
			input{
				&gent.ContentChoice{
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
									Text: "The order is paid.",
								},
							},
						},
					},
				},
			},
			expected{summary: `<prior_work_summary>
The order is paid.
</prior_work_summary>`},
		},
		{"unselected summary", input{&gent.ContentChoice{
			Completion: gent.ModelCompletion{Status: gent.ModelStatusAnswer},
			Parts: []gent.ContentPart{&gent.AssistantContent{
				Type: gent.AssistantContentFinalAnswerCandidate, MessageId: "summary",
				Content: []gent.ContentPart{gent.TextPart("The order is paid.")},
			}},
		}}, expected{modelFailure: true,
			err: `gent: answer contains candidate "summary" but CandidateSource.MessageIds is empty`}},
		{"commentary only",
			input{&gent.ContentChoice{Completion: gent.ModelCompletion{
				Status:         gent.ModelStatusAnswer,
				ProviderReason: "stop",
			}, Parts: []gent.ContentPart{&gent.AssistantContent{
				Type: gent.AssistantContentCommentary, MessageId: "comment",
				Content: []gent.ContentPart{gent.TextContent{Text: "I will summarize the order."}},
			},
			},
			}}, expected{err: "summarization model returned no summary text"}},
		{"reasoning only",
			input{&gent.ContentChoice{Completion: gent.ModelCompletion{
				Status:         gent.ModelStatusAnswer,
				ProviderReason: "stop",
			}, Parts: []gent.ContentPart{&gent.AssistantContent{
				Type: gent.AssistantContentReasoning, MessageId: "reason",
				Content: []gent.ContentPart{gent.TextContent{Text: "Check payment."}},
			},
			},
			}}, expected{err: "summarization model returned no summary text"}},
		{
			"unknown metadata only",
			input{
				&gent.ContentChoice{
					Completion: gent.ModelCompletion{

						Status:         gent.ModelStatusAnswer,
						ProviderReason: "stop",
					},
					Parts: []gent.ContentPart{
						&gent.AssistantContent{
							Type:      "status",
							MessageId: "status",
							Content: []gent.ContentPart{
								gent.TextContent{
									Text: "Preparing summary.",
								},
							},
						},
					},
				},
			},
			expected{err: "summarization model returned no summary text"},
		},
		{"empty candidate",
			input{
				&gent.ContentChoice{
					Completion: gent.ModelCompletion{Status: gent.ModelStatusAnswer, ProviderReason: "stop"},
				},
			},
			expected{err: "summarization model returned no summary text"}},
		{
			"blank candidate",
			input{
				&gent.ContentChoice{
					Completion: gent.ModelCompletion{

						Status:         gent.ModelStatusAnswer,
						ProviderReason: "stop",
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
									Text: `
	 `,
								},
							},
						},
					},
				},
			},
			expected{err: "summarization model returned no summary text"},
		},
		{
			"truncated summary",
			input{
				&gent.ContentChoice{

					Completion: gent.ModelCompletion{

						Status:         gent.ModelStatusIncomplete,
						ProviderReason: "max_output_tokens",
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

								gent.TextContent{Text: "The order is"},
							},
						},
					},
				},
			},
			expected{err: "summarization model returned incomplete instead of a completed summary"},
		},
		{
			"tool request with text",
			input{
				&gent.ContentChoice{

					Completion: gent.ModelCompletion{

						Status:         gent.ModelStatusToolCalls,
						ProviderReason: "tool_calls",
					},
					CandidateSource: &gent.ContentSource{
						MessageIds: []string{
							"answer",
						},
					},
					Parts: append(
						[]gent.ContentPart{
							&gent.AssistantContent{
								Type:      gent.AssistantContentFinalAnswerCandidate,
								MessageId: "answer",
								Content: []gent.ContentPart{

									gent.TextContent{Text: "Check payment first."},
								},
							},
						},
						[]gent.ContentPart{&gent.ModelToolCallRequest{ID: "call-1", Type: "function",
							FunctionCall: &gent.FunctionCall{Name: "lookup", Arguments: `{}`}}}...,
					),
				},
			},
			expected{err: "summarization model returned tool_calls instead of a completed summary"},
		},
		{
			"continuation with text",
			input{
				&gent.ContentChoice{

					Continuation: &gent.ProviderContinuation{Provider: "fixture"},
					Completion: gent.ModelCompletion{

						Status:         gent.ModelStatusContinue,
						ProviderReason: "pause_turn",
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

								gent.TextContent{Text: "The order is"},
							},
						},
					},
				},
			},
			expected{err: "summarization model returned continue instead of a completed summary"},
		},
		{
			"unknown completion state",
			input{
				&gent.ContentChoice{

					Completion: gent.ModelCompletion{

						Status:         gent.ModelStatusFailed,
						ProviderReason: "unknown",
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

								gent.TextContent{Text: "The order is paid."},
							},
						},
					},
				},
			},
			expected{err: "summarization model returned failed instead of a completed summary"},
		},
		{
			"answer with tool calls",
			input{
				&gent.ContentChoice{

					Completion: gent.ModelCompletion{
						Status: gent.ModelStatusAnswer,
					},
					CandidateSource: &gent.ContentSource{
						MessageIds: []string{
							"answer",
						},
					},
					Parts: append(
						[]gent.ContentPart{
							&gent.AssistantContent{
								Type:      gent.AssistantContentFinalAnswerCandidate,
								MessageId: "answer",
								Content: []gent.ContentPart{
									gent.TextContent{
										Text: "Check payment first.",
									},
								},
							},
						},
						[]gent.ContentPart{
							&gent.ModelToolCallRequest{
								ID:           "call-1",
								Type:         "function",
								FunctionCall: &gent.FunctionCall{Name: "lookup", Arguments: `{}`},
							},
						}...,
					),
				},
			},
			expected{modelFailure: true, err: "gent: answer completion contains tool calls"},
		},
		{
			"answer with refusal data",
			input{
				&gent.ContentChoice{

					Completion: gent.ModelCompletion{
						Status: gent.ModelStatusAnswer,
						Refusal: &gent.ModelRefusal{
							Code: "blocked",
						},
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
									Text: "Check payment first.",
								},
							},
						},
					},
				},
			},
			expected{modelFailure: true, err: `gent: completion "answer" has inconsistent refusal data`},
		},
		{"invalid custom state", input{&gent.ContentChoice{
			Completion: gent.ModelCompletion{Status: "custom"},
		}}, expected{modelFailure: true, err: `gent: unknown model completion "custom"`}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			model := tt.NewMockModel().AddRawResponse(&gent.ModelCallResponse{
				Choices: []*gent.ContentChoice{test.input.choice},
			})
			execCtx := tt.NewContext(t, &gent.Config{Runtime: tt.Runtime(model)})
			defer execCtx.Release()
			if !assert.NoError(t, execCtx.AppendRecord(&gent.HistoryEntry{
				Messages: []*gent.MessageContent{{Role: gent.ChatMessageTypeHuman,
					Parts: []gent.ContentPart{gent.TextContent{Text: "The order is paid."}}}},
			}, true)) {
				return
			}
			// This unit test inspects an unsaved proposal. It does not create an execution savepoint.
			original, err := execCtx.Scratchpad()
			if !assert.NoError(t, err) {
				return
			}
			originalBytes, err := execCtx.Codecs().Marshal(original)
			if !assert.NoError(t, err) {
				return
			}
			draft := execCtx.ContextDraft()
			strategy := compaction.NewSummarization(gent.DefaultModelId)
			update, err := core.ProposeCompaction(execCtx, strategy)
			if test.expected.err != "" {
				wantError := test.expected.err
				if test.expected.modelFailure {
					callId := execCtx.ContextId() + ":model:1"
					wantError = fmt.Sprintf("summarization model call: gent: model stream/response "+
						"for call %q in run %q turn %q context %q: gent: model call %q choice 0: %s",
						callId, execCtx.RunId(), execCtx.TurnId(), execCtx.ContextId(), callId, wantError)
				}
				assert.EqualError(t, err, wantError)
				assert.Nil(t, update)
				active, readErr := execCtx.Scratchpad()
				assert.NoError(t, readErr)
				assert.Equal(t, original, active)
				assert.Equal(t, draft, execCtx.ContextDraft())
				return
			}
			if !assert.NoError(t, err) || !assert.NoError(t, execCtx.UpdateHistory(*update)) {
				return
			}
			active, err := execCtx.Scratchpad()
			if !assert.NoError(t, err) || !assert.Len(t, active, 1) {
				return
			}
			assert.Equal(t, []*gent.MessageContent{{Role: gent.ChatMessageTypeHuman,
				Parts: []gent.ContentPart{gent.TextPart(summaryIntro + test.expected.summary)}}},
				active[0].Messages)
			assert.Equal(t, update.Active, execCtx.ContextDraft().Active)
			// Compact proposes a selection; it must not mutate the borrowed source records.
			afterBytes, err := execCtx.Codecs().Marshal(original)
			assert.NoError(t, err)
			assert.Equal(t, originalBytes, afterBytes)
		})
	}
}
