package liveclient

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConcurrentRequestsKeepTheirResponses(t *testing.T) {
	t.Setenv("GENT_LIVE_REPORT_DIR", t.TempDir())
	t.Setenv("GENT_TEST_OPENAI_RPM", "1200")
	arrived := make(chan string, 3)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err) {
			return
		}
		arrived <- string(data)
		select {
		case <-r.Context().Done():
			return
		case <-release:
			_, err := w.Write(data)
			assert.NoError(t, err)
		}
	}))
	defer server.Close()
	defer close(release)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	type result struct{ sent, received string }
	results := make(chan result, 3)
	for _, prompt := range []string{"one", "two", "three"} {
		c, err := New("OpenAI", "model", t.Name()+"/"+prompt, nil)
		require.NoError(t, err)
		req, err := http.NewRequestWithContext(ctx, "POST", server.URL+"/v1/responses",
			strings.NewReader(prompt))
		require.NoError(t, err)
		go func() {
			answer := result{sent: prompt}
			response, err := c.RoundTrip(req)
			if err == nil {
				data, readErr := io.ReadAll(response.Body)
				err = errors.Join(readErr, response.Body.Close())
				answer.received = string(data)
			}
			if err != nil {
				answer.received = err.Error()
			}
			results <- answer
		}()
	}
	// The service withholds all answers until it has received all three distinct requests.
	// Serializing the entire HTTP call would expire the context here.
	var requests []string
	for range 3 {
		select {
		case value := <-arrived:
			requests = append(requests, value)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	slices.Sort(requests)
	assert.Equal(t, []string{"one", "three", "two"}, requests)
	for range 3 {
		release <- struct{}{}
	}
	answers := map[string]string{}
	for range 3 {
		answer := <-results
		answers[answer.sent] = answer.received
	}
	assert.Equal(t, map[string]string{"one": "one", "two": "two", "three": "three"}, answers)
}

func TestRetryAfterIsSharedAndBounded(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GENT_LIVE_REPORT_DIR", dir)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
			_, err := io.WriteString(w, "temporary rate limit")
			assert.NoError(t, err)
		}
	}))
	defer server.Close()
	send := func(ctx context.Context, c *Client) (int, string, error) {
		req, err := http.NewRequestWithContext(ctx, "POST", server.URL+"/v1/messages", nil)
		require.NoError(t, err)
		res, err := c.RoundTrip(req)
		if err != nil {
			return 0, "", err
		}
		data, err := io.ReadAll(res.Body)
		return res.StatusCode, string(data), errors.Join(err, res.Body.Close())
	}
	c, err := New("Anthropic", "model", "first", nil)
	require.NoError(t, err)
	earliestRetry := time.Now().Add(time.Second)
	status, body, err := send(t.Context(), c)
	require.NoError(t, err)
	assert.Equal(t, 429, status)
	assert.Equal(t, "temporary rate limit", body)
	// A fresh feature process starts with the saved quota file and no process-local state.
	copied := t.TempDir()
	data, err := os.ReadFile(filepath.Join(dir, "anthropic.quota.json"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(copied, "anthropic.quota.json"), data, 0600))
	t.Setenv("GENT_LIVE_REPORT_DIR", copied)
	peer, err := New("Anthropic", "other-model", "second", nil)
	require.NoError(t, err)
	short, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	_, _, err = send(short, peer)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Equal(t, int32(1), calls.Load())
	other, err := New("OpenAI", "other-model", "independent", nil)
	require.NoError(t, err)
	status, _, err = send(t.Context(), other)
	require.NoError(t, err)
	assert.Equal(t, 200, status)
	status, _, err = send(t.Context(), peer)
	require.NoError(t, err)
	assert.Equal(t, 200, status)
	assert.Equal(t, int32(3), calls.Load())
	assert.False(t, time.Now().Before(earliestRetry))
}

func TestIdentificationAndTrace(t *testing.T) {
	type input struct{ provider, method, path, idHeader string }
	type expected struct {
		agent, referrer, title string
		trace                  bool
	}
	type scenario struct {
		name     string
		input    input
		expected expected
	}
	const identity = "gent-live-tests/v1.2.3"
	const agent = "adapter/1 " + identity + " (+" + repository + ")"
	cases := []scenario{
		{"responses", input{"OpenAI", "POST", "/v1/responses", "x-request-id"},
			expected{agent, "", "", true}},
		{"messages", input{"Anthropic", "POST", "/v1/messages", "request-id"},
			expected{agent, "", "", true}},
		{"generate", input{"Gemini", "POST", "/models/test:streamGenerateContent", "x-goog-request-id"},
			expected{agent, "", "", true}},
		{"catalog", input{"OpenRouter", "GET", "/models/app/model/endpoints", "x-request-id"},
			expected{agent, repository, identity, true}},
		{"external media", input{"OpenAI", "GET", "/media/photo", ""}, expected{agent: "adapter/1"}},
		{"OAuth", input{"VertexAI", "POST", "/token", ""}, expected{agent: "adapter/1"}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("GENT_LIVE_REPORT_DIR", dir)
			t.Setenv("GENT_LIVE_VERSION", "v1.2.3")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, test.expected.agent, r.UserAgent())
				assert.Equal(t, test.expected.referrer, r.Header.Get("HTTP-Referer"))
				assert.Equal(t, test.expected.title, r.Header.Get("X-OpenRouter-Title"))
				if test.input.idHeader != "" {
					w.Header().Set(test.input.idHeader, "remote-id")
				}
			}))
			defer server.Close()
			c, err := NewFixture(test.input.provider, "configured", "parent-test", server.URL)
			require.NoError(t, err)
			ctx := WithTestName(t.Context(), t.Name())
			req, err := http.NewRequestWithContext(ctx, test.input.method, server.URL+test.input.path, nil)
			require.NoError(t, err)
			req.Header.Set("User-Agent", "adapter/1")
			req.Header.Set("Authorization", "Bearer "+GoogleFixtureKey)
			started := time.Now().UTC()
			res, err := c.RoundTrip(req)
			require.NoError(t, err)
			require.NoError(t, res.Body.Close())
			assert.Equal(t, "adapter/1", req.UserAgent())
			file, err := os.Open(c.trace)
			if !test.expected.trace {
				assert.ErrorIs(t, err, os.ErrNotExist)
				return
			}
			require.NoError(t, err)
			defer func() { assert.NoError(t, file.Close()) }()
			scanner := bufio.NewScanner(file)
			require.True(t, scanner.Scan())
			var record traceRecord
			require.NoError(t, json.Unmarshal(scanner.Bytes(), &record))
			assert.False(t, record.Time.Before(started))
			assert.Equal(t, "UTC", record.Time.Location().String())
			want := traceRecord{record.Time, strings.ToLower(test.input.provider), t.Name(),
				"configured", "", "request", 200, "remote-id", ""}
			data, err := json.Marshal(want)
			require.NoError(t, err)
			assert.JSONEq(t, string(data), scanner.Text())
			assert.False(t, scanner.Scan())
			assert.NoError(t, scanner.Err())
		})
	}
}
