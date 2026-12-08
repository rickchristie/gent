package liveclient_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/integrationtest/liveclient"
	"github.com/rickchristie/gent/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A model override on the request can differ from the adapter default. Count what reached the
// HTTP server to prove an unknown pin is rejected before a paid call could start.
func TestReleaseChecksEffectiveModel(t *testing.T) {
	type input struct{ model, override string }
	type expected struct{ sent, cause string }
	type testCase struct {
		name string
		input
		expected
	}
	t.Setenv("GENT_LIVE_REVIEWED_MODELS", `main
pin`)
	cases := []testCase{
		{"primary", input{"main", ""}, expected{sent: "main"}},
		{"pinned test", input{"pin", ""}, expected{sent: "pin"}},
		{"reviewed override", input{"main", "pin"}, expected{sent: "pin"}},
		{"unreviewed override", input{"main", "other"},
			expected{cause: `gent live tests: openai model "other" is outside the release review`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sent := make(chan string, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct{ Model string }
				if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&request)) {
					return
				}
				sent <- request.Model
				w.Header().Set("Content-Type", "application/json")
				_, err := io.WriteString(w, `{"id":"reply","status":"completed","output":[]}`)
				assert.NoError(t, err)
			}))
			defer server.Close()
			client, err := liveclient.New("openai", tc.model, t.Name(), nil)
			require.NoError(t, err)
			model := client.Observe(models.NewResponses(&models.ResponsesConfig{
				Provider: "openai", BaseURL: server.URL, Model: tc.model, APIKey: "fixture",
				HTTPClient: &http.Client{Transport: client},
			}))
			req := gent.NewModelCallRequest([]*gent.ModelMessage{
				gent.TextParts(gent.ChatMessageTypeHuman, "hello"),
			})
			req.Options.Model = tc.override
			stream, err := model.GenerateContentStream(t.Context(), req)
			require.NoError(t, err)
			defer stream.Close()
			for range stream.Chunks() {
			}
			_, err = stream.Response()
			if tc.cause != "" {
				assert.EqualError(t, err, fmt.Sprintf("Post %q: %s", server.URL+"/responses", tc.cause))
			} else {
				assert.NoError(t, err)
			}
			var actual string
			select {
			case actual = <-sent:
			default:
			}
			assert.Equal(t, tc.sent, actual)
		})
	}
}
