package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/rickchristie/gent/integrationtest/liveclient"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Use the real Gemini adapter, chat HTTP handlers, tools, and replay checks. Only the
// model service is a fixture. Its URL and key are independent of any personal account.
func TestGeminiChatScenarios(t *testing.T) {
	type input struct{ id scenarioId }
	type expected struct{ email, secondTool, secondArgs string }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	cases := []testCase{
		{"airline", input{scenarioAirline}, expected{"john.smith@email.com",
			"get_booking_info", `{"booking_id":"BK001"}`}},
		{"ecommerce", input{scenarioEcommerce}, expected{"alex.rivera@email.com",
			"get_orders", `{"customer_id":"C001"}`}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			var scenario scenarioInfo
			for _, candidate := range scenarios {
				if candidate.Id == test.input.id {
					scenario = candidate
				}
			}
			require.Equal(t, test.input.id, scenario.Id)
			tool := func(name, args string) string {
				return fmt.Sprintf(`{"functionCall":{"name":%q,"args":%s}}`, name, args)
			}
			replies := []string{
				`{"text":"Check the supplied account.","thought":true},` +
					`{"text":"I will look up the customer."},` +
					tool("get_customer_info", fmt.Sprintf(`{"email":%q}`, test.expected.email)),
				tool(test.expected.secondTool, test.expected.secondArgs),
				`{"text":"I checked the customer and their records."}`,
				fmt.Sprintf(`{"text":%q}`, test.expected.email),
			}
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, liveclient.GoogleFixtureKey, r.Header.Get("X-Goog-Api-Key"))
				n := int(calls.Add(1))
				if n > len(replies) {
					http.Error(w, "unexpected model request", http.StatusBadRequest)
					return
				}
				var body struct {
					Contents []struct {
						Role  string
						Parts []struct{ Text string }
					}
				}
				if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&body)) {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if n == len(replies) {
					var prompts []string
					for _, message := range body.Contents {
						for _, part := range message.Parts {
							if message.Role == "user" && part.Text != "" {
								prompts = append(prompts, part.Text)
							}
						}
					}
					assert.Equal(t, []string{scenario.Investigation, chatEmailFollowUp}, prompts)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, err := fmt.Fprintf(w, "data: "+
					`{"candidates":[{"content":{"role":"model","parts":[%s]},"finishReason":"STOP"}]}`+
					"\n\n", replies[n-1])
				assert.NoError(t, err)
			}))
			defer server.Close()
			factory, err := providerModel("gemini", 0, map[string]string{
				geminiFixtureURL: server.URL,
			}, t.Name())
			require.NoError(t, err)
			checkChatScenario(t, "gemini", scenario, factory, demoEmbedder{})
			assert.Equal(t, int32(len(replies)), calls.Load())
		})
	}
}

// A stale project .env and inherited Gemini key must never select the live adapter in a browser
// test. Use invalid file contents to prove that this path does not even parse the file.
func TestAutomatedGeminiIgnoresPersonalConfig(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"),
		[]byte("module github.com/rickchristie/gent"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".env"), []byte("= 'unterminated"), 0600))
	t.Setenv("CHAT_LIVE_TEST_NAME", t.Name())
	t.Setenv("GENT_TEST_GEMINI_KEY", "sentinel")
	t.Setenv("GENT_TEST_GEMINI_URL", "http://127.0.0.1:1")
	t.Setenv(geminiFixtureURL, "")
	name, settings, err := prepareProvider(dir, "gemini", nil, io.Discard)
	require.NoError(t, err)
	assert.Equal(t, "gemini", name)
	assert.Equal(t, map[string]string{geminiFixtureURL: ""}, settings)
	factory, err := providerModel(name, 0, settings, t.Name())
	assert.Nil(t, factory)
	assert.EqualError(t, err,
		"gent tests: fixture requires an HTTP origin with a loopback IP and port")
}
