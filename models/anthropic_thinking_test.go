package models

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/stretchr/testify/assert"
)

// Both a compaction and a change to a tool catalog can invalidate some earlier
// signatures. Let the service check each block against the real request prefix.
func TestAnthropicThinkingOnReplay(t *testing.T) {
	type input struct {
		model    string
		items    string
		settings string
	}
	type expected struct {
		items    string
		thinking string
		beta     string
		drops    any
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	const haiku = "claude-haiku-5-5"
	const visible = `[{"type":"text","text":"Checking."}]`
	const signed = `[{"type":"thinking","thinking":"","signature":"stored"},
{"type":"redacted_thinking","data":"redacted"},{"type":"text","text":"Checking."}]`
	const reasoning = `[{"type":"thinking","thinking":"Read the order.","signature":"stored"},
{"type":"text","text":"Checking."}]`
	const adaptive = `{"type":"adaptive","block_binding":{"prefix_mismatch_behavior":"drop_block"}}`
	const explicit = `{"type":"adaptive","block_binding":{"prefix_mismatch_behavior":"error"}}`
	const disabled = `{"type":"disabled"}`
	const between = `{"type":"between_tools"}`
	const beta = "thinking-binding-controls-2026-08-01"
	for _, test := range []testCase{
		{"no signed blocks", input{haiku, visible, ""}, expected{visible, "", "", nil}},
		{"empty and redacted", input{haiku, signed, ""},
			expected{signed, adaptive, beta, 2}},
		{"adaptive settings", input{"claude-sonnet-5-6", reasoning,
			`{"type":"adaptive","display":"omitted"}`}, expected{reasoning,
			`{"type":"adaptive","display":"omitted","block_binding":{
"prefix_mismatch_behavior":"drop_block"}}`, beta, 2}},
		{"explicit policy", input{haiku, reasoning, explicit},
			expected{reasoning, explicit, beta, nil}},
		{"disabled", input{haiku, signed, disabled}, expected{visible, disabled, "", nil}},
		{"between tools", input{haiku, reasoning, between}, expected{visible, between, "", nil}},
		{"legacy model", input{"claude-sonnet-4-6", reasoning, ""},
			expected{reasoning, "", "", nil}},
	} {
		t.Run(test.name, func(t *testing.T) {
			type body struct {
				Thinking json.RawMessage
				Messages []struct{ Content json.RawMessage }
			}
			var sent body
			var header string
			client := &http.Client{Transport: responseTransport(func(req *http.Request) (
				*http.Response, error,
			) {
				header = req.Header.Get("Anthropic-Beta")
				if err := json.NewDecoder(req.Body).Decode(&sent); err != nil {
					return nil, err
				}
				answer := `{"model":"claude-haiku-5-5","stop_reason":"end_turn",
"content":[{"type":"text","text":"Done."}]}`
				if test.expected.drops != nil {
					answer = `{"stop_reason":"end_turn","input_transformations":[
{"type":"thinking_dropped","reason":"prefix_binding_mismatch"},
{"type":"other","reason":"other"},
{"type":"thinking_dropped","reason":"prefix_binding_mismatch"}],
"content":[{"type":"text","text":"Done."}]}`
				}
				return fixtureHTTP(answer, "application/json"), nil
			})}
			model := NewAnthropic(&Config{Model: test.input.model, HTTPClient: client})
			saved := &gent.ProviderContinuation{Provider: "anthropic"}
			assert.NoError(t, json.Unmarshal([]byte(test.input.items), &saved.Items))
			request := gent.NewModelCallRequest([]*gent.ModelMessage{
				gent.TextParts(gent.ChatMessageTypeHuman, "Check the order."),
				{Role: gent.ChatMessageTypeAI, Continuation: saved},
				gent.TextParts(gent.ChatMessageTypeHuman, "Summarize."),
			})
			var settings map[string]any
			if test.input.settings != "" {
				assert.NoError(t, json.Unmarshal([]byte(test.input.settings), &settings))
				request.Options.Metadata = map[string]any{"anthropic": map[string]any{
					"thinking": settings,
				}}
			}
			stream, err := model.GenerateContentStream(t.Context(), request)
			if !assert.NoError(t, err) {
				return
			}
			for range stream.Chunks() {
			}
			response, err := stream.Response()
			if !assert.NoError(t, err) || !assert.Len(t, sent.Messages, 3) {
				return
			}
			assert.Equal(t, test.expected.beta, header)
			assert.JSONEq(t, test.expected.items, string(sent.Messages[1].Content))
			if test.expected.thinking == "" {
				assert.Nil(t, sent.Thinking)
			} else {
				assert.JSONEq(t, test.expected.thinking, string(sent.Thinking))
			}
			assert.Equal(t, test.expected.drops,
				response.Info.RawGenerationInfo["thinking_prefix_mismatches"])
			items, err := json.Marshal(saved.Items)
			assert.NoError(t, err)
			assert.JSONEq(t, test.input.items, string(items))
			if settings != nil {
				original, err := json.Marshal(settings)
				assert.NoError(t, err)
				assert.JSONEq(t, test.input.settings, string(original))
			}
		})
	}
}
