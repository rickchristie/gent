package models_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/compaction"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/rickchristie/gent/models"
	"github.com/rickchristie/gent/output"
	"github.com/rickchristie/gent/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These fixtures test the real HTTP encoders and stream decoders. A fake Model would miss the
// loss of ordered message blocks or tool arguments at the HTTP boundary.
func TestNativeHTTP_ToolRoundTrip(t *testing.T) {
	type input struct {
		provider string
		newModel func(*httptest.Server) (gent.Model, error)
	}
	type expected struct{ path string }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	cases := []testCase{
		{"vLLM", input{"vllm", func(server *httptest.Server) (gent.Model, error) {
			return models.NewVLLM(&models.Config{APIKey: "test-key", Model: "wire-test",
				BaseURL: server.URL + "/v1", HTTPClient: server.Client()}), nil
		}}, expected{"/v1/chat/completions"}},
		{"Anthropic", input{"anthropic", func(server *httptest.Server) (gent.Model, error) {
			return models.NewAnthropic(&models.Config{APIKey: "test-key", Model: "wire-test",
				BaseURL: server.URL + "/v1", HTTPClient: server.Client()}), nil
		}}, expected{"/v1/messages"}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			var lock sync.Mutex
			var requests []map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				lock.Lock()
				defer lock.Unlock()
				assert.Equal(t, test.expected.path, r.URL.Path)
				assert.Equal(t, http.MethodPost, r.Method)
				var body map[string]any
				if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&body)) {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				requests = append(requests, body)
				data, err := os.ReadFile(filepath.Join("testdata", fmt.Sprintf(
					"native-%s-%d.sse", test.input.provider, len(requests))))
				if !assert.NoError(t, err) {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, err = w.Write(data)
				assert.NoError(t, err)
			}))
			defer server.Close()
			client, err := test.input.newModel(server)
			if !assert.NoError(t, err) {
				return
			}
			var got []map[string]any
			agent := react.NewLoop(gent.DefaultModelId, output.NewTextOutput()).
				WithCallOptions(gent.WithTemperature(0.5), gent.WithTopP(1), gent.WithMaxTokens(100))
			chain := toolchain.New().RegisterTool(gent.DefineTool("lookup",
				func(
					_ context.Context, _ gent.LoopData, args map[string]any,
				) (*gent.ToolExecutionResponse, error) {
					got = append(got, args)
					return capturedToolResponse("record", nil)
				}).Description("Read a record").ParameterSchema(nil).MustBuild())
			runner := executor.NewRunner(agent, &gent.Config{
				Runtime:   tt.Runtime(client),
				ToolChain: chain})
			execCtx, err := runner.NewExecutionContext(context.Background(), t.Name())
			if !assert.NoError(t, err) {
				return
			}
			defer execCtx.Release()
			value, result, err := runner.NewTurn(execCtx, &gent.Task{
				Instructions: []*gent.ModelMessage{gent.TextParts(gent.ChatMessageTypeSystem,
					"Read records.")}, Messages: []*gent.ModelMessage{gent.TextParts(
					gent.ChatMessageTypeHuman, "Read two records.")}})
			if !assert.NoError(t, err) {
				return
			}
			assert.Equal(t, "Done.", value)
			assert.Equal(t, &gent.ExecutionResult{Status: gent.ExecutionFinished,
				TurnId: execCtx.TurnId(), TerminationReason: gent.TerminationSuccess,
				Output: []gent.ContentPart{gent.TextPart("Done.")}}, result)
			assert.Equal(t, []map[string]any{{"id": json.Number("1")}, {"id": json.Number("2")}}, got)
			lock.Lock()
			defer lock.Unlock()
			data, err := os.ReadFile(filepath.Join("testdata",
				"native-"+test.input.provider+"-requests.json"))
			if !assert.NoError(t, err) {
				return
			}
			var want []map[string]any
			assert.NoError(t, json.Unmarshal(data, &want))
			assert.Equal(t, want, requests)
		})
	}
}

// A different summary provider cannot replay the main model's opaque items. Check the
// actual encoded request, including parallel results and the absence of callable tools.
func TestNativeSummaryAcrossProviders(t *testing.T) {
	type input struct {
		model             func(*models.Config) gent.Model
		fixture, mimeType string
		hooks             *gent.Hooks
		toolOnly          bool
	}
	type expected struct{ path, body string }
	type testCase struct {
		name string
		in   input
		want expected
	}
	const vllm = `{
		"model":"wire-test", "stream":true, "stream_options":{"include_usage":true},
		"messages":[
			{"role":"system","content":"Read."},
			{"role":"user","content":"Read two records."},
			{"role":"assistant","tool_calls":[
				{"id":"call-a","type":"function","function":{"name":"lookup","arguments":"{\"id\":1}"}},
				{"id":"call-b","type":"function","function":{"name":"lookup","arguments":"{\"id\":2}"}}
			]},
			{"role":"tool","tool_call_id":"call-a","content":"record 1"},
			{"role":"tool","tool_call_id":"call-b","content":"record 2"},
			{"role":"user","content":"Keep both IDs."}
		]
	}`
	const anthropic = `{
		"model":"wire-test", "max_tokens":4096, "stream":true,
		"system":[{"type":"text","text":"Read."}],
		"messages":[
			{"role":"user","content":[{"type":"text","text":"Read two records."}]},
			{"role":"assistant","content":[
				{"type":"text","text":"Checking."},
				{"type":"tool_use","id":"call-a","name":"lookup","input":{"id":1}},
				{"type":"tool_use","id":"call-b","name":"lookup","input":{"id":2}}
			]},
			{"role":"user","content":[
				{"type":"tool_result","tool_use_id":"call-a",
				 "content":[{"type":"text","text":"record 1"}]},
				{"type":"tool_result","tool_use_id":"call-b",
				 "content":[{"type":"text","text":"record 2"}]}
			]},
			{"role":"user","content":[
				{"type":"text","text":"Keep both IDs."}
			]}
		]
	}`
	const ollama = `{
		"model":"wire-test", "stream":true,
		"messages":[
			{"role":"system","content":"Read."},
			{"role":"user","content":"Read two records."},
			{"role":"assistant","content":"Checking.","tool_calls":[
				{"id":"call-a","function":{"name":"lookup","arguments":{"id":1}}},
				{"id":"call-b","function":{"name":"lookup","arguments":{"id":2}}}
			]},
			{"role":"tool","tool_call_id":"call-b","tool_name":"lookup","content":"record 2"},
			{"role":"tool","tool_call_id":"call-a","tool_name":"lookup","content":"record 1"},
			{"role":"user","content":"Keep both IDs."}
		]
	}`
	// Reverse the replies. Neither order nor tool name establishes which result belongs
	// to each lookup. The provider needs both IDs on the wire.
	reverse := &gent.Hooks{BeforeModelCall: func(
		_ context.Context, event *gent.BeforeModelCallEvent,
	) error {
		if event.StreamTopicId == "compaction" {
			messages := event.Request.Messages
			messages[3], messages[4] = messages[4], messages[3]
		}
		return nil
	}}
	for _, tc := range []testCase{
		{"vLLM without assistant text", input{
			model:   func(cfg *models.Config) gent.Model { return models.NewVLLM(cfg) },
			fixture: "native-vllm-2.sse", mimeType: "text/event-stream", toolOnly: true,
		}, expected{"/v1/chat/completions", vllm}},
		{"Anthropic", input{
			model:   func(cfg *models.Config) gent.Model { return models.NewAnthropic(cfg) },
			fixture: "native-anthropic-2.sse", mimeType: "text/event-stream",
		}, expected{"/v1/messages", anthropic}},
		{"Ollama", input{
			model:   func(cfg *models.Config) gent.Model { return models.NewOllama(cfg) },
			fixture: "output-ollama-answer.ndjson", mimeType: "application/x-ndjson", hooks: reverse,
		}, expected{"/v1/api/chat", ollama}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			var body []byte
			transport := nativeStopTransport(func(req *http.Request) (*http.Response, error) {
				calls = append(calls, req.URL.Path)
				var fixture string
				mimeType := "text/event-stream"
				switch len(calls) {
				case 1:
					fixture = "native-vllm-1.sse"
				case 2:
					var err error
					body, err = io.ReadAll(req.Body)
					if err != nil {
						return nil, err
					}
					fixture = tc.in.fixture
					mimeType = tc.in.mimeType
				case 3:
					fixture = "native-vllm-2.sse"
				default:
					return nil, fmt.Errorf("unexpected request %d", len(calls))
				}
				data, err := os.ReadFile(filepath.Join("testdata", fixture))
				if err != nil {
					return nil, err
				}
				if len(calls) == 1 && tc.in.toolOnly {
					// A tool-only response has no assistant text field in the original record.
					data = bytes.Replace(data, []byte(`, "content": "Checking."`), nil, 1)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(data)),
					Header: http.Header{"Content-Type": {mimeType}}}, nil
			})
			cfg := &models.Config{Model: "wire-test", APIKey: "test-key",
				BaseURL: "https://fixture.invalid/v1", HTTPClient: &http.Client{Transport: transport}}
			chain := toolchain.New().RegisterTool(gent.DefineTool("lookup", func(
				_ context.Context, _ gent.LoopData, args map[string]any,
			) (*gent.ToolExecutionResponse, error) {
				return capturedToolResponse(fmt.Sprintf("record %v", args["id"]), nil)
			}).Description("Read a record").ParameterSchema(nil).MustBuild())
			runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
				&gent.Config{
					Runtime: gent.NewRuntime(gent.ModelRegistry{
						gent.DefaultModelId: models.NewVLLM(cfg), "summary": tc.in.model(cfg),
					}),
					ToolChain:          chain,
					Hooks:              tc.in.hooks,
					CompactionTrigger:  compaction.NewStatThresholdTrigger().OnCounter(gent.SCIterations, 1),
					CompactionStrategy: compaction.NewSummarization("summary").WithPrompt("Keep both IDs."),
				})
			task := gent.NewTask(gent.TextPart("Read two records."))
			task.Instructions = []*gent.ModelMessage{gent.TextParts(gent.ChatMessageTypeSystem, "Read.")}
			value, _, err := runner.Run(t.Context(), t.Name(), task)
			require.NoError(t, err)
			assert.Equal(t, "Done.", value)
			assert.Equal(t, []string{"/v1/chat/completions", tc.want.path, "/v1/chat/completions"}, calls)
			assert.JSONEq(t, tc.want.body, string(body))
		})
	}
}
