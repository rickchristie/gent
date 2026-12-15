package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Eligible live providers use this transport only behind liveclient's destination checks.
// Keep it before TestMain disables implicit network access for every model test.
var liveModelTransport = http.DefaultTransport

var errImplicitTestHTTP = errors.New("gent model tests require a fixture or live test HTTP client")

func TestMain(m *testing.M) {
	// CRITICAL: direct go test runs can inherit a maintainer's Gemini keys and gcloud login.
	// Set an empty ADC file so Google's SDK cannot fall back to a personal file or cloud metadata.
	// Vertex authentication tests install their own generated credentials and token transport.
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if key == "GEMINI_API_KEY" || key == "GOOGLE_API_KEY" ||
			strings.HasPrefix(key, "GENT_TEST_GEMINI_") || strings.HasPrefix(key, "GENT_TEST_VERTEXAI_") {
			if err := os.Unsetenv(key); err != nil {
				log.Fatal(err)
			}
		}
	}
	if err := os.Setenv("GOOGLE_APPLICATION_CREDENTIALS", os.DevNull); err != nil {
		log.Fatal(err)
	}
	// A validation regression must fail locally even if a fixture forgot to inject a transport.
	// This also covers zero-value http.Client instances and the package-level http.Get/Post calls.
	http.DefaultTransport = responseTransport(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil {
			return nil, errors.Join(errImplicitTestHTTP, r.Body.Close())
		}
		return nil, errImplicitTestHTTP
	})
	os.Exit(m.Run())
}

// Use a server we own as the destination. Even if the guard breaks, this test cannot contact
// Google. Exercise the same default transport a provider uses when no test client is supplied.
func TestModelTestsBlockImplicitHTTP(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the implicit transport sent a request")
	}))
	defer server.Close()
	response, err := http.Get(server.URL)
	if response != nil {
		require.NoError(t, response.Body.Close())
	}
	assert.Nil(t, response)
	assert.ErrorIs(t, err, errImplicitTestHTTP)
	assert.Equal(t, os.DevNull, os.Getenv("GOOGLE_APPLICATION_CREDENTIALS"))
	for _, name := range []string{"GOOGLE_API_KEY", "GEMINI_API_KEY", "GENT_TEST_GEMINI_KEY"} {
		_, present := os.LookupEnv(name)
		assert.False(t, present, name)
	}
}

// Hold all three requests inside the mock transport before returning any response. This
// exercises one shared adapter under overlap, even when go test runs subtests in sequence.
func TestGoogleConcurrentStreams(t *testing.T) {
	type result struct {
		text   string
		status gent.ModelStatus
		err    error
	}
	for _, provider := range []string{"gemini", "vertexai"} {
		t.Run(provider, func(t *testing.T) {
			const count = 3
			var started atomic.Int32
			ready := make(chan struct{})
			model := fixtureModel(provider, &http.Client{Transport: responseTransport(func(
				r *http.Request,
			) (*http.Response, error) {
				var request struct {
					Contents []struct{ Parts []struct{ Text string } }
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					return nil, err
				}
				if started.Add(1) == count {
					close(ready)
				}
				select {
				case <-r.Context().Done():
					return nil, r.Context().Err()
				case <-ready:
				}
				text := request.Contents[0].Parts[0].Text
				return fixtureHTTP(providerTextResponse(t, provider, text), "application/json"), nil
			})})
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			outputs := make([]chan result, count)
			for i := range count {
				outputs[i] = make(chan result, 1)
				go func() {
					text := fmt.Sprintf("gent-%d", i)
					req := gent.NewModelCallRequest([]*gent.ModelMessage{
						gent.TextParts(gent.ChatMessageTypeHuman, text)})
					stream, err := model.GenerateContentStream(ctx, req)
					if err != nil {
						outputs[i] <- result{err: err}
						return
					}
					defer stream.Close()
					for range stream.Chunks() {
					}
					response, err := stream.Response()
					if err != nil {
						outputs[i] <- result{err: err}
						return
					}
					choice := response.Choices[0]
					outputs[i] <- result{
						gent.ContentText(choice.CandidateContent()), choice.Completion.Status, nil}
				}()
			}
			for i, output := range outputs {
				assert.Equal(t, result{fmt.Sprintf("gent-%d", i), gent.ModelStatusAnswer, nil}, <-output)
			}
		})
	}
}

// A fixed native function call drives real tool search and program execution. Verify the
// accepted inner calls and their data so a mock that returns only final text cannot pass.
func TestGoogleNativeToolProgram(t *testing.T) {
	type input struct{ search bool }
	type expected struct{ steps []string }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	cases := []testCase{
		{"program", input{false}, expected{[]string{"run_code", "answer"}}},
		{"search and program", input{true},
			expected{[]string{"tool_registry_search", "run_code", "answer"}}},
	}
	const code = `const first = tool.call({tool:"lookup",args:{id:"start"}});
const data = first.parts.find(part => part.kind === "data").data;
tool.call({tool:"read",args:{id:data.next_id}});`
	for _, provider := range []string{"gemini", "vertexai"} {
		for _, test := range cases {
			t.Run(provider+"/"+test.name, func(t *testing.T) {
				var calls []string
				chain, err := liveToolChain(&calls, test.input.search)
				require.NoError(t, err)
				index := 0
				model := fixtureModel(provider, &http.Client{Transport: responseTransport(func(
					r *http.Request,
				) (*http.Response, error) {
					if index >= len(test.expected.steps) {
						return nil, fmt.Errorf("unexpected fixture call %d", index)
					}
					step := test.expected.steps[index]
					index++
					if step == "answer" {
						text := providerTextResponse(t, provider, "record-finished")
						return fixtureHTTP(text, "application/json"), nil
					}
					args := map[string]string{"code": code}
					if step == "tool_registry_search" {
						args = map[string]string{"query": "lookup|read", "query_type": "regex"}
					}
					data, err := json.Marshal(args)
					if err != nil {
						return nil, err
					}
					raw := fmt.Sprintf(`{"functionCall":{"name":%q,"args":%s}}`, step, data)
					reply := `{"candidates":[{"content":{"role":"model","parts":[` + raw +
						`]},"finishReason":"STOP"}]}`
					return fixtureHTTP(reply, "application/json"), nil
				})})
				runner, execCtx := newModelExecution(t, t.Context(),
					react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
					&gent.Config{
						Runtime:   tt.Runtime(model),
						ToolChain: chain, Limits: gent.DefaultLimits()})
				task := gent.NewTask(gent.TextPart("Read the record."))
				answer, result, err := runner.NewTurn(execCtx, task)
				require.NoError(t, err)
				assert.Equal(t, "record-finished", answer)
				assert.Equal(t, gent.TerminationSuccess, result.TerminationReason)
				assert.Equal(t, []string{"lookup:start", "read:record-9"}, calls)
				programs, err := liveProgramCalls(execCtx)
				require.NoError(t, err)
				assert.Equal(t, [][]liveProgramCall{{
					{"lookup", &responseInput{ID: "start"}, `{"next_id":"record-9"}`, nil},
					{"read", &responseInput{ID: "record-9"}, "record-finished", nil},
				}}, programs)
				assert.Equal(t, len(test.expected.steps), index)
			})
		}
	}
}
