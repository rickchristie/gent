package compaction_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/compaction"
	"github.com/rickchristie/gent/executor"
	core "github.com/rickchristie/gent/internal/core"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/rickchristie/gent/output"
	"github.com/rickchristie/gent/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSummarization_NativeToolEvidence(t *testing.T) {
	type input struct {
		content string
		kind    gent.AssistantContentType
	}
	type expected struct {
		omitFirst bool
		err       error
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	cases := []testCase{
		{"calls without assistant text", input{"", gent.AssistantContentIntermediary}, expected{}},
		{"calls with assistant text", input{"I will read both records.",
			gent.AssistantContentIntermediary}, expected{}},
		{"empty thinking before calls", input{"", gent.AssistantContentReasoning},
			expected{omitFirst: true}},
		{"reasoning before calls", input{"provider note", gent.AssistantContentReasoning},
			expected{omitFirst: true}},
	}
	for _, test := range cases {
		t.Run(
			test.name,
			func(t *testing.T) {
				model := tt.NewMockModel().AddRawResponse(
					&gent.ModelCallResponse{

						Choices: []*gent.ContentChoice{
							{
								Completion: gent.ModelCompletion{

									Status: gent.ModelStatusToolCalls,
								},
								Parts: append(
									[]gent.ContentPart{
										&gent.AssistantContent{
											Type:      test.input.kind,
											MessageId: "answer",
											Content: []gent.ContentPart{

												gent.TextContent{Text: test.input.content},
											},
										},
									},
									[]gent.ContentPart{
										&gent.ModelToolCallRequest{
											ID:   "call-a",
											Type: "function",
											FunctionCall: &gent.FunctionCall{

												Name:      "lookup",
												Arguments: `{"id":7}`,
											},
										},
										&gent.ModelToolCallRequest{
											ID:   "call-b",
											Type: "function",
											FunctionCall: &gent.FunctionCall{

												Name:      "lookup",
												Arguments: `{"id":8}`,
											},
										},
									}...,
								),
							},
						},
					},
				)
				chain := toolchain.New().RegisterTool(gent.DefineTool("lookup",
					func(
						_ context.Context, _ gent.LoopData, args map[string]any,
					) (*gent.ToolExecutionResponse, error) {
						return capturedToolResponse(fmt.Sprintf("record %v", args["id"]), nil)
					}).Description("Read").ParameterSchema(nil).MustBuild())
				var originals []*gent.HistoryEntry
				codecs := gent.NewCodecRegistry()
				recorder := &nativeSummaryRecorder{codecs: codecs}
				summary := tt.NewMockModel().AddResponse("Read records 7 and 8.", 0, 0)
				loop := &nativeSummaryLoop{Agent: react.NewLoop(gent.DefaultModelId, output.NewTextOutput())}
				loop.check = func(execCtx *gent.ExecutionContext, result *gent.AgentLoopResult) {
					assert.Equal(t, &gent.AgentLoopResult{Action: gent.LAContinue}, result)
					original, err := execCtx.Scratchpad()
					if !assert.NoError(t, err) {
						return
					}
					strategy := compaction.NewSummarization("summary").WithPrompt("Summarize.")
					update, err := core.ProposeCompaction(execCtx, strategy)
					if !assert.Equal(t, test.expected.err, err) {
						return
					}
					if !assert.Len(t, original, 2) || !assert.Len(t, original[1].Messages, 3) {
						return
					}
					want := []*gent.ModelMessage{human("Read both records.")}
					for i, m := range original[1].Messages {
						parts := m.Parts
						if i == 0 && test.expected.omitFirst {
							require.Len(t, parts, 3)
							assert.Equal(t, []gent.ContentPart{gent.TextPart(test.input.content)},
								gent.AssistantParts(parts, gent.AssistantContentReasoning))
							parts = parts[1:]
						}
						want = append(want, &gent.ModelMessage{Role: m.Role, Parts: parts})
					}
					want = append(want, human("Summarize."))
					assert.Equal(t, [][]*gent.ModelMessage{want}, summary.CapturedMessages)
					assert.Empty(t, summary.CapturedRequests[0].Options.Tools)
					assert.NoError(t, execCtx.UpdateHistory(*update))
					active, err := execCtx.Scratchpad()
					if !assert.NoError(t, err) || !assert.Len(t, active, 2) {
						return
					}
					assert.Equal(t, update.Active, execCtx.ContextDraft().Active)
					assert.Equal(t, original[0].Messages, active[0].Messages)
					assert.Equal(t, []*gent.MessageContent{{Role: gent.ChatMessageTypeHuman,
						Parts: []gent.ContentPart{gent.TextPart(summaryIntro + `<prior_work_summary>
Read records 7 and 8.
</prior_work_summary>`)}}}, active[1].Messages)
					originals = original
				}
				runner := executor.NewRunner(loop, &gent.Config{
					Runtime:   gent.NewRuntime(gent.ModelRegistry{gent.DefaultModelId: model, "summary": summary}),
					ToolChain: chain, Codecs: codecs, Recorder: recorder,
				})
				execCtx, err := runner.NewExecutionContext(context.Background(), t.Name())
				if !assert.NoError(t, err) {
					return
				}
				t.Cleanup(execCtx.Release)
				answer, _, err := runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Read both records.")))
				assert.NoError(t, err)
				assert.Equal(t, "checked", answer)
				// Full archive replay owns the originals after compact execution state prunes them.
				for _, entry := range originals {
					saved, found := recorder.view.History.Entry(entry.Id)
					assert.True(t, found)
					assert.Equal(t, entry, saved)
				}
			},
		)
	}
}

func TestSummarization_TextAndMedia(t *testing.T) {
	model := tt.NewMockModel().AddResponse("Two records.", 0, 0)
	execCtx := tt.NewContext(t, &gent.Config{Runtime: tt.Runtime(model)})
	assert.NoError(t, execCtx.AppendRecord(&gent.HistoryEntry{Messages: []*gent.MessageContent{
		{Role: gent.ChatMessageTypeHuman, Parts: []gent.ContentPart{
			gent.TextContent{Text: "Read the image."},
			gent.ImageURLContent{URL: "https://example.com/image.png"},
		}},
		{Role: gent.ChatMessageTypeAI, Parts: []gent.ContentPart{
			gent.TextContent{Text: "The image has two records."},
		}},
	}}, true))
	strategy := compaction.NewSummarization(gent.DefaultModelId).WithPrompt("Summarize.")
	_, err := core.ProposeCompaction(execCtx, strategy)
	assert.NoError(t, err)
	assert.Equal(t, [][]*gent.ModelMessage{{
		{Role: gent.ChatMessageTypeHuman, Parts: []gent.ContentPart{
			gent.TextPart("Read the image."), gent.ImageURLPart("https://example.com/image.png"),
		}},
		gent.TextParts(gent.ChatMessageTypeAI, "The image has two records."),
		human("Summarize."),
	}}, model.CapturedMessages)
}

// The real ReAct iteration runs inside an admitted turn so native tools cross normal saves.
// The check inspects compaction before the fixture supplies its accepted text result.
type nativeSummaryLoop struct {
	*react.Agent[string]
	check func(*gent.ExecutionContext, *gent.AgentLoopResult)
}

func (loop *nativeSummaryLoop) Next(execCtx *gent.ExecutionContext) (*gent.AgentLoopResult, error) {
	result, err := loop.Agent.Next(execCtx)
	if err != nil {
		return nil, err
	}
	loop.check(execCtx, result)
	return gent.AcceptOutput(execCtx, &gent.OutputResult[string]{Accepted: true, Value: "checked",
		Content: []gent.ContentPart{gent.TextPart("checked")}}, nil)
}

// Encode and decode each read-only batch before archive replay so the view owns its input.
type nativeSummaryRecorder struct {
	codecs *gent.CodecRegistry
	view   *gent.RunView
}

func (recorder *nativeSummaryRecorder) Save(_ context.Context, batch *gent.SaveBatch,
	_ func() (*gent.RunState, error),
) error {
	data, err := recorder.codecs.Marshal(batch)
	if err != nil {
		return err
	}
	var owned gent.SaveBatch
	if err := recorder.codecs.Unmarshal(data, &owned); err != nil {
		return err
	}
	if recorder.view == nil {
		recorder.view = gent.NewRunView(batch.RunId)
	}
	result, err := recorder.view.Apply(&owned, recorder.codecs)
	if err != nil {
		return err
	}
	if result.Status != gent.ApplyApplied {
		return fmt.Errorf("archive apply: %s: %s", result.Status, result.Detail)
	}
	return nil
}

// Portable content can cross model boundaries. An opaque continuation alone cannot give
// the summary model evidence about the original response.
func TestSummaryPortableEvidence(t *testing.T) {
	type input struct{ parts []gent.ContentPart }
	type expected struct {
		messages [][]*gent.ModelMessage
		err      string
	}
	type row struct {
		name string
		in   input
		want expected
	}
	native := &gent.ProviderContinuation{Provider: "original", Items: []json.RawMessage{
		json.RawMessage(`{"opaque":"original provider only"}`),
	}}
	reasoning := &gent.AssistantContent{Type: gent.AssistantContentReasoning, MessageId: "r",
		Content: []gent.ContentPart{gent.TextPart("provider note")}}
	visible := &gent.AssistantContent{Type: gent.AssistantContentCommentary, MessageId: "c",
		Content: []gent.ContentPart{gent.TextPart("<thinking>quoted text</thinking>")}}
	cached := gent.CachedContent{ContentPart: reasoning,
		CacheControl: &gent.CacheControl{Type: "ephemeral"}}
	for _, tc := range []row{
		{"portable answer", input{[]gent.ContentPart{gent.TextPart("Done.")}},
			expected{messages: [][]*gent.ModelMessage{{
				gent.TextParts(gent.ChatMessageTypeAI, "Done."),
				human("Summarize."),
			}}}},
		{"opaque only", input{}, expected{err: "message 0 has no portable content"}},
		{"reasoning alone leaves no empty assistant message", input{[]gent.ContentPart{reasoning}},
			expected{messages: [][]*gent.ModelMessage{{human("Summarize.")}}}},
		{"cached reasoning and visible commentary", input{[]gent.ContentPart{
			cached, visible, &cached, gent.TextPart("Done."), reasoning,
		}}, expected{messages: [][]*gent.ModelMessage{{
			{Role: gent.ChatMessageTypeAI, Parts: []gent.ContentPart{visible, gent.TextPart("Done.")}},
			human("Summarize."),
		}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := tt.NewMockModel().AddResponse("Summary.", 1, 1)
			execCtx := tt.NewContext(t, &gent.Config{Runtime: tt.Runtime(model)})
			require.NoError(t, execCtx.AppendRecord(&gent.HistoryEntry{
				Messages: []*gent.MessageContent{{
					Role: gent.ChatMessageTypeAI, Parts: tc.in.parts, Continuation: native,
				}},
			}, true))
			before := execCtx.ContextDraft()
			plan, err := core.ProposeCompaction(execCtx,
				compaction.NewSummarization(gent.DefaultModelId).WithPrompt("Summarize."))
			if tc.want.err != "" {
				assert.Nil(t, plan)
				assert.EqualError(t, err, fmt.Sprintf("gent: summary entry %q: %s",
					before.Active[0], tc.want.err))
			} else {
				require.NoError(t, err)
				assert.NotNil(t, plan)
			}
			assert.Equal(t, tc.want.messages, model.CapturedMessages)
			assert.Equal(t, before, execCtx.ContextDraft())
		})
	}
}
