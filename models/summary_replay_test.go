package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/compaction"
	"github.com/rickchristie/gent/output"
	"github.com/rickchristie/gent/toolchain"
	"github.com/stretchr/testify/assert"
)

// Interrupt the worker after the lookup. The new worker can use a different summary
// model. It must reuse the lookup and keep the original reasoning in the archive.
func TestSummaryReplayAfterRestore(t *testing.T) {
	type input struct {
		provider, model string
		hookModel       string
		edit            bool
	}
	type expected struct {
		native  bool
		visible string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	const luna = "gpt-6-luna"
	const thinking = `{"type":"reasoning","id":"reason-7","encrypted_content":"sealed",
"summary":[{"type":"summary_text","text":"Check the record before continuing."}]}`
	const comment = `{"type":"message","role":"assistant","phase":"commentary",
"content":[{"type":"output_text","text":"Checking."}]}`
	const call = `{"type":"function_call","call_id":"call-7","name":"lookup","arguments":"{\"id\":7}"}`
	const original = "[" + thinking + "," + comment + "," + call + "]"
	const first = `{"status":"completed","model":"gpt-6-luna","output":` + original + "}"
	for _, test := range []testCase{
		{"same model", input{"openai", luna, "", false}, expected{true, "Checking."}},
		{"same family", input{"openai", "gpt-6-luna-2026-12-01", "", false},
			expected{true, "Checking."}},
		{"new family", input{"openai", "gpt-5.5", "", false}, expected{false, "Checking."}},
		{"other provider", input{"xai", luna, "", false}, expected{false, "Checking."}},
		{"hook switches model", input{"openai", luna, "gpt-5.5", false},
			expected{false, "Checking."}},
		{"hook edits assistant", input{"openai", luna, "", true}, expected{false, "Edited."}},
	} {
		t.Run(test.name, func(t *testing.T) {
			requests, lookups := 0, 0
			var sent struct{ Input json.RawMessage }
			client := &http.Client{Transport: responseTransport(func(req *http.Request) (
				*http.Response, error,
			) {
				requests++
				switch requests {
				case 1:
					return fixtureHTTP(first, "application/json"), nil
				case 2:
					if err := json.NewDecoder(req.Body).Decode(&sent); err != nil {
						return nil, err
					}
					return fixtureHTTP(providerTextResponse(t, "openai", "Record 7."),
						"application/json"), nil
				case 3:
					return fixtureHTTP(providerTextResponse(t, "openai", "Done."),
						"application/json"), nil
				default:
					return nil, fmt.Errorf("unexpected request %d", requests)
				}
			})}
			tool := gent.DefineTool("lookup", func(
				_ context.Context, _ gent.LoopData, in providerLookupInput,
			) (*gent.ToolExecutionResponse, error) {
				lookups++
				return capturedToolResponse(fmt.Sprintf("record-%d", in.ID), nil)
			}).Description("Read a record.").MustBuild()
			main := NewResponses(&ResponsesConfig{Provider: "openai", Model: luna, HTTPClient: client})
			config := func(summary gent.Model, hooks *gent.Hooks) *gent.Config {
				return &gent.Config{
					Runtime: gent.NewRuntime(gent.ModelRegistry{
						gent.DefaultModelId: main, "summary": summary,
					}),
					ToolChain:          toolchain.New().RegisterTool(tool),
					CompactionTrigger:  compaction.NewStatThresholdTrigger().OnCounter(gent.SCToolCalls, 1),
					CompactionStrategy: compaction.NewSummarization("summary").WithPrompt("Summarize."),
					Hooks:              hooks,
				}
			}
			interrupted := errors.New("stop before summary")
			cfg := config(main, &gent.Hooks{BeforeModelCall: func(_ context.Context,
				event *gent.BeforeModelCallEvent,
			) error {
				if event.StreamTopicId == "compaction" {
					return interrupted
				}
				return nil
			}})
			loop := react.NewLoop(gent.DefaultModelId, output.NewTextOutput())
			runner, execCtx := newModelExecution(t, t.Context(), loop, cfg)
			// Check each snapshot against replay from the first stored batch. Both
			// recovery paths need the originating model, even after a tool completes.
			store := cfg.Recorder.(*modelTestStore)
			var replay *gent.RunState
			store.afterSave = func(batch *gent.SaveBatch) {
				if replay == nil {
					replay = gent.NewRunState(batch.RunId)
				}
				data, err := cfg.Codecs.Marshal(batch)
				if !assert.NoError(t, err) {
					return
				}
				receipt := batch.Receipt()
				applied, err := replay.ApplyStoredBatch(data, &receipt, cfg.Codecs)
				if !assert.NoError(t, err) {
					return
				}
				assert.Equal(t, &gent.ApplyStateResult{Status: gent.ApplyApplied}, applied)
				snapshot, err := cfg.Codecs.MarshalRunState(replay)
				assert.NoError(t, err)
				assert.JSONEq(t, string(store.saved), string(snapshot))
			}
			_, _, err := runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Read 7.")))
			if !assert.ErrorIs(t, err, interrupted) {
				return
			}
			summary := NewResponses(&ResponsesConfig{Provider: test.input.provider,
				Model: test.input.model, HTTPClient: client})
			restart := config(summary, &gent.Hooks{BeforeModelCall: func(_ context.Context,
				event *gent.BeforeModelCallEvent,
			) error {
				if event.StreamTopicId != "compaction" {
					return nil
				}
				if test.input.hookModel != "" {
					event.Request.Options.Model = test.input.hookModel
				}
				if test.input.edit {
					msg := event.Request.Messages[1]
					msg.Parts[0].(*gent.AssistantContent).Content[0] = gent.TextPart("Edited.")
				}
				return nil
			}})
			next, restored := restoreModelExecution(t, t.Context(), loop, restart, store.saved)
			answer, _, err := next.Continue(restored)
			if !assert.NoError(t, err) {
				return
			}
			assert.Equal(t, "Done.", answer)
			assert.Equal(t, 1, lookups)
			assert.Equal(t, 3, requests)
			want := original[1 : len(original)-1]
			if !test.expected.native {
				want = fmt.Sprintf(`{"role":"assistant","phase":"commentary","content":[
{"type":"output_text","text":%q}]},%s`, test.expected.visible, call)
			}
			assert.JSONEq(t, fmt.Sprintf(`[
{"role":"user","content":[{"type":"input_text","text":"Read 7."}]},
%s,
{"type":"function_call_output","call_id":"call-7","output":"record-7"},
{"role":"user","content":[{"type":"input_text","text":"Summarize."}]}
]`, want), string(sent.Input))
			var archived []json.RawMessage
			for _, entry := range store.view.History.Entries {
				for _, msg := range entry.Messages {
					if msg.Continuation != nil {
						archived = append(archived, msg.Continuation.Items...)
					}
				}
			}
			data, err := json.Marshal(archived)
			assert.NoError(t, err)
			assert.JSONEq(t, original, string(data))
		})
	}
}
