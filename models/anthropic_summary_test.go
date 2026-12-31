package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/compaction"
	"github.com/rickchristie/gent/output"
	"github.com/rickchristie/gent/toolchain"
	"github.com/stretchr/testify/assert"
)

// A native tool call without thinking can still be part of a later signature.
// The summary must have the same prefix as the main call that saw both exchanges.
func TestAnthropicSummaryPrefix(t *testing.T) {
	type input struct {
		restart bool
		model   string
		edit    bool
	}
	type expected struct {
		reuse bool
		model string
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	const haiku = "claude-haiku-5-5"
	const tool = `{"type":"tool_use","id":"call-%d","name":"lookup",
"input":{"id":%d},"caller":{"type":"direct"}}`
	const thinking = `{"type":"thinking","thinking":"","signature":"signed"},`
	const exchange = `{"model":"claude-haiku-5-5","stop_reason":"tool_use","content":[%s]}`
	const answer = `{"model":"claude-haiku-5-5","stop_reason":"end_turn",
"content":[{"type":"text","text":%q}]}`
	for _, tc := range []testCase{
		{"same model", input{}, expected{true, haiku}},
		{"restored prefix", input{restart: true}, expected{true, haiku}},
		{"hook changes model", input{model: "claude-sonnet-4-6"}, expected{false, "claude-sonnet-4-6"}},
		{"hook changes messages", input{edit: true}, expected{false, haiku}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent []map[string]any
			client := &http.Client{Transport: responseTransport(func(req *http.Request) (
				*http.Response, error,
			) {
				var body map[string]any
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					return nil, err
				}
				sent = append(sent, body)
				n := len(sent)
				var reply string
				switch n {
				case 1:
					reply = fmt.Sprintf(exchange, fmt.Sprintf(tool, n, n))
				case 2, 3:
					reply = fmt.Sprintf(exchange, thinking+fmt.Sprintf(tool, n, n))
				case 4:
					reply = fmt.Sprintf(answer, "Earlier results.")
				case 5:
					reply = fmt.Sprintf(answer, "Done.")
				default:
					return nil, fmt.Errorf("unexpected request %d", n)
				}
				return fixtureHTTP(reply, "application/json"), nil
			})}
			var calls []int
			lookup := gent.DefineTool("lookup", func(
				_ context.Context, _ gent.LoopData, in providerLookupInput,
			) (*gent.ToolExecutionResponse, error) {
				calls = append(calls, in.ID)
				return capturedToolResponse(fmt.Sprintf("record-%d", in.ID), nil)
			}).Description("Default.").MustBuild()
			model := NewAnthropic(&Config{Model: haiku, HTTPClient: client})
			interrupted := errors.New("stop before summary")
			config := func(stop bool) *gent.Config {
				before := func(_ context.Context, event *gent.BeforeModelCallEvent) error {
					if event.StreamTopicId != "compaction" {
						event.Request.Options.Tools[0].Function.Description = "Effective."
						return nil
					}
					if stop {
						return interrupted
					}
					if tc.in.model != "" {
						event.Request.Options.Model = tc.in.model
					}
					if tc.in.edit {
						event.Request.Messages[0] = gent.TextParts(gent.ChatMessageTypeSystem, "Edit.")
					}
					return nil
				}
				return &gent.Config{
					Runtime: gent.NewRuntime(gent.ModelRegistry{
						gent.DefaultModelId: model, "summary": model,
					}),
					ToolChain:         toolchain.New().RegisterTool(lookup),
					CompactionTrigger: compaction.NewStatThresholdTrigger().OnCounter(gent.SCToolCalls, 3),
					CompactionStrategy: compaction.NewSummarization("summary").
						WithKeepRecent(1).WithPrompt("Summarize."),
					Hooks: &gent.Hooks{BeforeModelCall: before},
				}
			}
			cfg := config(tc.in.restart)
			loop := react.NewLoop(gent.DefaultModelId, output.NewTextOutput())
			runner, execCtx := newModelExecution(t, t.Context(), loop, cfg)
			task := liveTask("Help.", "Read three records.")
			result, _, err := runner.NewTurn(execCtx, task)
			if tc.in.restart {
				if !assert.ErrorIs(t, err, interrupted) {
					return
				}
				saved := cfg.Recorder.(*modelTestStore).saved
				next, restored := restoreModelExecution(t, t.Context(), loop, config(false), saved)
				result, _, err = next.Continue(restored)
			}
			if !assert.NoError(t, err) || !assert.Len(t, sent, 5) {
				return
			}
			assert.Equal(t, "Done.", result)
			assert.Equal(t, []int{1, 2, 3}, calls)
			main, summary := sent[2], sent[3]
			assert.Equal(t, tc.want.model, summary["model"])
			assert.Equal(t, main["tools"], sent[4]["tools"])
			assert.Nil(t, sent[4]["tool_choice"])
			if !tc.want.reuse {
				assert.Nil(t, summary["tools"])
				assert.Nil(t, summary["tool_choice"])
				assert.Nil(t, summary["thinking"])
				return
			}
			if !assert.Len(t, main["tools"], 1) || !assert.Len(t, main["messages"], 5) {
				return
			}
			assert.Equal(t, "Effective.", main["tools"].([]any)[0].(map[string]any)["description"])
			for i, blocks := range []string{fmt.Sprintf(tool, 1, 1), thinking + fmt.Sprintf(tool, 2, 2)} {
				message := main["messages"].([]any)[2*i+1]
				raw, err := json.Marshal(message)
				assert.NoError(t, err)
				assert.JSONEq(t, `{"role":"assistant","content":[`+blocks+"]}", string(raw))
			}
			want := maps.Clone(main)
			want["messages"] = append(slices.Clone(main["messages"].([]any)), map[string]any{
				"role": "user", "content": []any{map[string]any{"type": "text", "text": "Summarize."}},
			})
			want["tool_choice"] = map[string]any{"type": "none"}
			assert.Equal(t, want, summary)
		})
	}
}
