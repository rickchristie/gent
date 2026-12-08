// Package liveclient identifies and paces the HTTP requests made by Gent's live tests.
package liveclient

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rickchristie/gent"
)

const repository = "https://github.com/rickchristie/gent"

// Purpose belongs in scenarios that permit explanatory text. The transport never edits a prompt.
const Purpose = "This is an automated integration test for Gent, an open-source Go library " +
	"for building AI agents (" + repository + ")."

// Client shares one request schedule per provider. Each adapter keeps its own test and model name.
type Client struct {
	provider, model, test, agent string
	base                         http.RoundTripper
	pace                         *pacer
	trace                        string
	fixtureHost                  string
	reviewedModels               []string
}

// New uses base for network I/O. A nil base selects the standard HTTP transport.
func New(provider, model, test string, base http.RoundTripper) (*Client, error) {
	return newClient(provider, model, test, base, "")
}

func newClient(provider, model, test string, base http.RoundTripper, fixtureHost string) (
	*Client, error,
) {
	provider = strings.ToLower(provider)
	if !filepath.IsLocal(provider) || filepath.Base(provider) != provider {
		return nil, fmt.Errorf("invalid live provider name %q", provider)
	}
	dir := os.Getenv("GENT_LIVE_REPORT_DIR")
	// A local fixture has its own schedule. Personal account quotas cannot select or delay it.
	pace := &pacer{rpm: 120}
	if fixtureHost == "" {
		var err error
		pace, err = sharedPacer(provider, dir)
		if err != nil {
			return nil, err
		}
	}
	if base == nil {
		base = http.DefaultTransport
	}
	client := &Client{provider: provider, model: model, test: test, base: base, pace: pace,
		agent: "gent-live-tests/" + version(), fixtureHost: fixtureHost}
	if ids := os.Getenv("GENT_LIVE_REVIEWED_MODELS"); ids != "" && fixtureHost == "" {
		client.reviewedModels = strings.Split(ids, "\n")
	}
	if dir != "" {
		client.trace = filepath.Join(dir, provider+".jsonl")
	}
	return client, nil
}

func version() string {
	if v := os.Getenv("GENT_LIVE_VERSION"); v != "" {
		return v
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				return setting.Value
			}
		}
	}
	return "dev"
}

type testNameKey struct{}
type callKey struct{}

// WithTestName identifies a subtest that shares its adapter with other subtests.
func WithTestName(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, testNameKey{}, name)
}

type callInfo struct {
	id, model string
	output    int
}

type traceRecord struct {
	Time       time.Time `json:"utc"`
	Provider   string    `json:"provider"`
	Test       string    `json:"test"`
	Model      string    `json:"model"`
	Call       string    `json:"localCall,omitempty"`
	Event      string    `json:"event"`
	Status     int       `json:"httpStatus,omitempty"`
	RequestID  string    `json:"requestId,omitempty"`
	ResponseID string    `json:"responseId,omitempty"`
}

func (c *Client) record(ctx context.Context, event string) traceRecord {
	test, _ := ctx.Value(testNameKey{}).(string)
	call, _ := ctx.Value(callKey{}).(callInfo)
	return traceRecord{Time: time.Now().UTC(), Provider: c.provider, Test: first(test, c.test),
		Model: first(call.model, c.model), Call: call.id, Event: event}
}

func first(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func (c *Client) write(record traceRecord) error {
	if c.trace == "" {
		// Default fixture runs must not emit support records that look like live Google calls.
		// The trace tests supply a private directory and still check the complete records.
		if c.fixtureHost != "" {
			return nil
		}
		return json.NewEncoder(os.Stderr).Encode(record)
	}
	file, err := os.OpenFile(c.trace, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	return errors.Join(json.NewEncoder(file).Encode(record), file.Close())
}

// RoundTrip accounts for physical model requests, including catalog lookups and corrected calls.
// OAuth and attachment downloads use the original transport. Never resend a body here. The caller
// owns retries and sees the provider's original status and body, including a final 429.
func (c *Client) RoundTrip(r *http.Request) (*http.Response, error) {
	ctx := r.Context()
	call, _ := ctx.Value(callKey{}).(callInfo)
	err := c.checkDestination(r, call.model)
	// A regression can pin a model or override it on one call. Check the effective model
	// before transport so a new pin cannot silently spend credits outside the release review.
	model := first(call.model, c.model)
	if err == nil && len(c.reviewedModels) != 0 && !slices.Contains(c.reviewedModels, model) {
		err = fmt.Errorf("gent live tests: %s model %q is outside the release review", c.provider, model)
	}
	if err != nil {
		if r.Body != nil {
			err = errors.Join(err, r.Body.Close())
		}
		return nil, err
	}
	path := r.URL.Path
	catalog := c.provider == "openrouter" && r.Method == http.MethodGet &&
		strings.HasSuffix(path, "/endpoints")
	generation := r.Method == http.MethodPost && (strings.HasSuffix(path, "/responses") ||
		strings.HasSuffix(path, "/messages") || strings.HasSuffix(path, "/chat/completions") ||
		strings.HasSuffix(path, "/api/chat") || strings.HasSuffix(path, ":streamGenerateContent"))
	if !generation && !catalog {
		return c.base.RoundTrip(r)
	}
	cost := tokenCost{}
	if generation {
		cost = tokenCost{input: max(1, r.ContentLength), output: int64(call.output)}
		if cost.output == 0 {
			// Some test calls leave the output ceiling to the model. Reserve an allowance
			// without changing the native request or claiming an exact token count.
			cost.output = 4096
		}
	}
	if err := c.pace.wait(ctx, cost); err != nil {
		if r.Body != nil {
			err = errors.Join(err, r.Body.Close())
		}
		return nil, err
	}
	req := r.Clone(ctx)
	agent := strings.TrimSpace(req.UserAgent() + " " + c.agent + " (+" + repository + ")")
	req.Header.Set("User-Agent", agent)
	if c.provider == "openrouter" {
		req.Header.Set("HTTP-Referer", repository)
		req.Header.Set("X-OpenRouter-Title", c.agent)
	}
	record := c.record(ctx, "request")
	response, err := c.base.RoundTrip(req)
	if err != nil {
		return nil, errors.Join(err, c.write(record))
	}
	record.Status = response.StatusCode
	record.RequestID = first(response.Header.Get("X-Request-Id"), response.Header.Get("Request-Id"),
		response.Header.Get("X-Goog-Request-Id"), response.Header.Get("X-Xai-Request-Id"))
	err = errors.Join(c.pace.observe(response.StatusCode, response.Header), c.write(record))
	if err != nil {
		return nil, errors.Join(err, response.Body.Close())
	}
	return response, nil
}

// Adapter includes the identity methods used to select native sampling and continuation options.
type Adapter interface {
	gent.Model
	ModelName() string
	Provider() string
}

type observedModel struct {
	Adapter
	client *Client
}

// Observe uses the adapter's decoded response ID when a service supplies it in the stream.
// HTTP errors still have their own trace record. Payloads and credentials never enter the trace.
func (c *Client) Observe(model Adapter) gent.Model { return &observedModel{model, c} }

func (m *observedModel) GenerateContentStream(ctx context.Context, req *gent.ModelCallRequest) (
	gent.Stream, error,
) {
	call := callInfo{id: rand.Text(), model: first(req.Options.Model, m.ModelName()),
		output: req.Options.MaxTokens}
	ctx = context.WithValue(ctx, callKey{}, call)
	stream, err := m.Adapter.GenerateContentStream(ctx, req)
	if err != nil {
		return nil, err
	}
	return &observedStream{Stream: stream, client: m.client, ctx: ctx}, nil
}

type observedStream struct {
	gent.Stream
	client *Client
	ctx    context.Context
	once   sync.Once
	err    error
}

func (s *observedStream) Response() (*gent.ModelCallResponse, error) {
	response, err := s.Stream.Response()
	if response == nil || response.Info == nil || response.Info.ProviderResponseId == "" {
		return response, err
	}
	s.once.Do(func() {
		record := s.client.record(s.ctx, "response")
		record.RequestID = response.Info.ProviderRequestId
		record.ResponseID = response.Info.ProviderResponseId
		s.err = s.client.write(record)
	})
	return response, errors.Join(err, s.err)
}
