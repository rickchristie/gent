package testutil

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/integrationtest/liveclient"
	"github.com/stretchr/testify/assert"
)

type modelRequestTransport func(*http.Request) (*http.Response, error)

func (f modelRequestTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestCreateModel_HTTPRequest(t *testing.T) {
	type input struct {
		modelName string
	}
	type expected struct {
		url     string
		authKey string
		auth    string
		version string
		body    string
		err     string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}

	// Stop at the transport so this test checks the real clients without live API calls.
	requestErr := errors.New("request captured")
	grok := expected{
		url: "https://api.x.ai/v1/responses", authKey: "Authorization", auth: "Bearer xai-key",
		err: `Post "https://api.x.ai/v1/responses": request captured`,
		body: `{
  "model": "grok-4.7",
  "input": [{"role": "user", "content": [{"type": "input_text", "text": "Hello"}]}],
  "stream": true,
  "store": false,
  "include": ["reasoning.encrypted_content"],
  "temperature": 0.7,
  "top_p": 0.95,
  "tools": []
}`,
	}
	cases := []testCase{
		{"default", input{}, grok},
		{"xAI", input{"grok-4.7"}, grok},
		{"OpenAI", input{"gpt-6-astra"}, expected{
			url:     "https://api.openai.com/v1/responses",
			authKey: "Authorization", auth: "Bearer openai-key",
			err: `Post "https://api.openai.com/v1/responses": request captured`,
			body: `{
  "model": "gpt-6-astra",
  "input": [{"role": "user", "content": [{"type": "input_text", "text": "Hello"}]}],
  "stream": true,
  "store": false,
  "include": ["reasoning.encrypted_content"],
  "tools": []
}`,
		}},
		{"Anthropic", input{"claude-fable-5-1"}, expected{
			url:     "https://api.anthropic.com/v1/messages",
			authKey: "X-Api-Key", auth: "anthropic-key", version: "2023-06-01",
			err: `Post "https://api.anthropic.com/v1/messages": request captured`,
			// An omitted sampling setting stays omitted so the provider uses its default.
			body: `{
  "model": "claude-fable-5-1",
  "messages": [{"role": "user", "content": [{"type": "text", "text": "Hello"}]}],
  "max_tokens": 4096,
  "stream": true
}`,
		}},
	}

	t.Setenv(envKeyXAI, "xai-key")
	t.Setenv(envKeyOpenAI, "openai-key")
	t.Setenv(envKeyAnthropic, "anthropic-key")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Each client reads the public default HTTP transport.
			// Keep these cases sequential and restore it after the stream producer stops.
			previous := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = previous })
			calls := 0
			http.DefaultTransport = modelRequestTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, tc.expected.url, r.URL.String())
				assert.Equal(t, tc.expected.auth, r.Header.Get(tc.expected.authKey))
				assert.Equal(t, tc.expected.version, r.Header.Get("Anthropic-Version"))
				var body json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					return nil, err
				}
				assert.JSONEq(t, tc.expected.body, string(body))
				if err := r.Body.Close(); err != nil {
					return nil, err
				}
				return nil, requestErr
			})
			model, err := CreateModel(tc.input.modelName)
			if !assert.NoError(t, err) {
				return
			}
			params := gent.DefaultSamplingParams(model)
			request := gent.NewModelCallRequest([]*gent.ModelMessage{
				gent.TextParts(gent.ChatMessageTypeHuman, "Hello"),
			})
			if value, send := params.Temperature.EffectiveValue(); send {
				request.Options.Temperature = &value
			}
			if value, send := params.TopP.EffectiveValue(); send {
				request.Options.TopP = &value
			}
			stream, err := model.GenerateContentStream(context.Background(), request)
			if !assert.NoError(t, err) {
				return
			}
			defer stream.Close()
			for range stream.Chunks() {
			}
			_, err = stream.Response()
			assert.EqualError(t, err, tc.expected.err)
			assert.Equal(t, 1, calls)
		})
	}
}

func TestScenarioTask(t *testing.T) {
	type input struct {
		enabled    bool
		suggestion string
	}
	type expected struct {
		calls    int
		messages []*gent.ModelMessage
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	const text = "Can I change my booking?"
	customer := gent.TextParts(gent.ChatMessageTypeHuman, text)
	guidance := gent.TextParts(gent.ChatMessageTypeHuman, `<policy_suggestion>
Check dates.
Confirm availability.
</policy_suggestion>`)
	for _, tc := range []testCase{
		{"disabled", input{}, expected{0, []*gent.ModelMessage{customer}}},
		{"empty", input{enabled: true}, expected{1, []*gent.ModelMessage{customer}}},
		{"policy", input{true, `Check dates.
Confirm availability.`}, expected{1, []*gent.ModelMessage{customer, guidance}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			scenario := ScenarioConfig{SystemPrompt: "Help.", CriticalRules: "Check permission.",
				CustomerRequest: text}
			if tc.in.enabled {
				scenario.PolicySuggester = func(ctx context.Context, request string) string {
					calls++
					assert.Equal(t, t.Context(), ctx)
					assert.Equal(t, text, request)
					return tc.in.suggestion
				}
			}
			want := &gent.Task{
				Instructions: []*gent.ModelMessage{gent.TextParts(gent.ChatMessageTypeSystem,
					liveclient.Purpose+`

Help.

Check permission.`)},
				Messages: tc.want.messages,
			}
			assert.Equal(t, want, scenario.task(t.Context()))
			assert.Equal(t, tc.want.calls, calls)
		})
	}
}
