package liveclient_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/integrationtest/liveclient"
	"github.com/rickchristie/gent/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Gemini can return its only support identifier inside a stream. Observe the same stream twice
// to check that the harness keeps its result and writes one support record for that response.
func TestStreamResponseIdentity(t *testing.T) {
	const payload = `data: {"responseId":"id-7","candidates":[{"content":{"parts":[{"text":"ok"}]}}]}

data: {"responseId":"id-7","candidates":[{"finishReason":"STOP","content":{"parts":[]}}]}

`
	dir := t.TempDir()
	t.Setenv("GENT_LIVE_REPORT_DIR", dir)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Contents []struct{ Parts []struct{ Text string } }
		}
		if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&request)) {
			return
		}
		assert.Equal(t, "return ok", request.Contents[0].Parts[0].Text)
		w.Header().Set("Content-Type", "text/event-stream")
		_, err := io.WriteString(w, payload)
		assert.NoError(t, err)
	}))
	defer server.Close()
	c, err := liveclient.NewFixture("Gemini", "default-model", t.Name(), server.URL)
	require.NoError(t, err)
	model := c.Observe(models.NewGemini(&models.Config{APIKey: "fixture", Model: "default-model",
		BaseURL: server.URL, HTTPClient: &http.Client{Transport: c}}))
	req := gent.NewModelCallRequest([]*gent.ModelMessage{
		gent.TextParts(gent.ChatMessageTypeHuman, "return ok")})
	req.Options.Model = "selected-model"
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	start := time.Now()
	stream, err := model.GenerateContentStream(ctx, req)
	require.NoError(t, err)
	defer stream.Close()
	for range stream.Chunks() {
	}
	for range 2 {
		response, err := stream.Response()
		require.NoError(t, err)
		require.Len(t, response.Choices, 1)
		assert.Equal(t, "ok", gent.ContentText(response.Choices[0].CandidateContent()))
		assert.Equal(t, "id-7", response.Info.ProviderResponseId)
	}
	data, err := os.ReadFile(filepath.Join(dir, "gemini.jsonl"))
	require.NoError(t, err)
	type record struct {
		UTC        time.Time
		Provider   string
		Test       string
		Model      string
		LocalCall  string
		Event      string
		HTTPStatus int
		RequestID  string
		ResponseID string
	}
	var rows []record
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var row record
		require.NoError(t, json.Unmarshal([]byte(line), &row))
		rows = append(rows, row)
	}
	require.Len(t, rows, 2)
	call := rows[0].LocalCall
	require.NotEmpty(t, call)
	assert.False(t, rows[0].UTC.Before(start))
	assert.False(t, rows[1].UTC.Before(rows[0].UTC))
	assert.Equal(t, []record{
		{rows[0].UTC, "gemini", t.Name(), "selected-model", call, "request", 200, "", ""},
		{rows[1].UTC, "gemini", t.Name(), "selected-model", call, "response", 0, "", "id-7"},
	}, rows)
}
