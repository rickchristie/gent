package liveclient

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type googleScopeTransport func(*http.Request) (*http.Response, error)

func (f googleScopeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Use a dummy base transport even for the rejection cases. If this rule regresses, the test
// can report the unexpected call without sending any data to the named host.
func TestGoogleTestScope(t *testing.T) {
	type input struct{ provider, model, url string }
	type expected struct {
		calls int
		err   string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	denied := expected{0, "gent live tests: Google model APIs use local fixtures only"}
	allowed := expected{1, ""}
	cases := []testCase{
		{"developer API", input{"Gemini", "test", "https://generativelanguage.googleapis.com"}, denied},
		{"Vertex OAuth", input{"VertexAI", "test", "https://oauth2.googleapis.com/token"}, denied},
		{"regional endpoint override", input{"openai", "alias",
			"https://us-east1-aiplatform.googleapis.com./v1/chat/completions"}, denied},
		{"gateway model", input{"OpenRouter", "google/gemini-test", "https://router.test"}, denied},
		{"unqualified Gemini model", input{"openai", "gemini-test", "https://router.test"}, denied},
		{"external Gemini proxy", input{"Gemini", "test", "https://proxy.test"}, denied},
		{"unpinned IPv4 proxy", input{"Gemini", "gemini-test", "http://127.0.0.1:1234"}, denied},
		{"unpinned IPv6 proxy", input{"VertexAI", "gemini-test", "http://[::1]:1234"}, denied},
		{"local model gateway", input{"vLLM", "google/gemini-pro", "http://127.0.0.1:9000"}, denied},
		{"Vertex resource at gateway", input{"OpenRouter",
			"projects/test/locations/test/publishers/google/models/gemini-pro",
			"https://router.test"}, denied},
		{"Google account", input{"OpenAI", "test", "https://accounts.google.com/o/oauth2/token"}, denied},
		{"Cloud metadata", input{"OpenAI", "test", "http://metadata.google.internal"}, denied},
		{"local non-Google server", input{"OpenAI", "test", "http://127.0.0.1:1234"}, allowed},
		{"other provider", input{"Anthropic", "test", "https://api.anthropic.com"}, allowed},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			actual := expected{}
			c := New(test.input.provider, test.input.model,
				googleScopeTransport(func(r *http.Request) (*http.Response, error) {
					actual.calls++
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{},
						Body: io.NopCloser(strings.NewReader(""))}, r.Body.Close()
				}))
			request, err := http.NewRequest(http.MethodPost, test.input.url, strings.NewReader("test"))
			require.NoError(t, err)
			response, err := c.RoundTrip(request)
			if response != nil {
				require.NoError(t, response.Body.Close())
			}
			if err != nil {
				actual.err = err.Error()
			}
			assert.Equal(t, test.expected, actual)
		})
	}
}

// Both servers belong to the test. If a future change follows the redirect, the second server
// records the failure without sending a request or a credential to a Google service.
func TestGoogleFixtureUsesOnlyItsOwnOriginAndKey(t *testing.T) {
	type input struct{ path, key, bearer string }
	type expected struct {
		requests, status int
		cause            string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	const credentials = "gent tests: Google fixtures accept only synthetic credentials"
	for _, tc := range []testCase{
		{"synthetic key", input{"/answer", GoogleFixtureKey, ""}, expected{1, 200, ""}},
		{"synthetic token", input{"/answer", "", "Bearer " + GoogleFixtureKey}, expected{1, 200, ""}},
		{"configured key", input{"/answer", "sentinel", ""}, expected{cause: credentials}},
		{"configured bearer", input{"/answer", "", "Bearer sentinel"}, expected{cause: credentials}},
		{"query key", input{"/answer?key=sentinel", "", ""}, expected{cause: credentials}},
		{"redirect", input{"/redirect", GoogleFixtureKey, ""}, expected{1, 0,
			"gent tests: request left its local HTTP fixture"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				t.Error("a request reached another server")
			}))
			defer other.Close()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.URL.Path == "/redirect" {
					http.Redirect(w, r, other.URL, http.StatusFound)
				}
			}))
			defer server.Close()
			transport, err := NewFixture("Gemini", "fixture", server.URL)
			require.NoError(t, err)
			req, err := http.NewRequest(http.MethodGet, server.URL+tc.input.path, nil)
			require.NoError(t, err)
			if tc.input.key != "" {
				req.Header.Set("X-Goog-Api-Key", tc.input.key)
			}
			if tc.input.bearer != "" {
				req.Header.Set("Authorization", tc.input.bearer)
			}
			res, err := (&http.Client{Transport: transport}).Do(req)
			actual := expected{requests: int(calls.Load())}
			if res != nil {
				actual.status = res.StatusCode
				require.NoError(t, res.Body.Close())
			}
			if err != nil {
				var issue *url.Error
				require.ErrorAs(t, err, &issue)
				actual.cause = issue.Err.Error()
			}
			assert.Equal(t, tc.expected, actual)
		})
	}
}

func TestGoogleFixtureOrigin(t *testing.T) {
	type input struct{ origin string }
	type expected struct{ ok bool }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, tc := range []testCase{
		{"IPv4", input{"http://127.0.0.1:12"}, expected{true}},
		{"IPv6", input{"http://[::1]:23"}, expected{true}},
		{"missing", input{}, expected{}},
		{"external", input{"https://generativelanguage.googleapis.com"}, expected{}},
		{"name", input{"http://localhost:45"}, expected{}},
		{"non-loopback IP", input{"http://192.0.2.1:80"}, expected{}},
		{"implicit port", input{"http://127.0.0.1"}, expected{}},
		{"credentials", input{"http://user:sentinel@127.0.0.1:45"}, expected{}},
		{"query", input{"http://127.0.0.1:45?key=sentinel"}, expected{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, err := NewFixture("Gemini", "fixture", tc.input.origin)
			if tc.expected.ok {
				require.NoError(t, err)
				require.NotNil(t, client)
				return
			}
			assert.Nil(t, client)
			assert.EqualError(t, err,
				"gent tests: fixture requires an HTTP origin with a loopback IP and port")
		})
	}
}

// A non-Google provider must not follow an HTTP redirect into Google's token or model API.
// The base transport is a mock so even a broken guard cannot send a packet to Google.
func TestLiveProviderBlocksGoogleOnRedirect(t *testing.T) {
	var calls []string
	const first = "https://provider.test/start"
	const destination = "https://oauth2.googleapis.com/token"
	client := New("OpenAI", "fixture", googleScopeTransport(func(
		r *http.Request,
	) (*http.Response, error) {
		calls = append(calls, r.URL.String())
		res := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody}
		if len(calls) == 1 {
			res.StatusCode = http.StatusFound
			res.Header.Set("Location", destination)
		}
		return res, nil
	}))
	res, err := (&http.Client{Transport: client}).Get(first)
	if res != nil {
		require.NoError(t, res.Body.Close())
	}
	assert.Nil(t, res)
	assert.EqualError(t, err,
		`Get "`+destination+`": gent live tests: Google model APIs use local fixtures only`)
	assert.Equal(t, []string{first}, calls)

	req, err := http.NewRequest(http.MethodGet, first, nil)
	require.NoError(t, err)
	req.Header.Set("X-Goog-Api-Key", "sentinel")
	res, err = client.RoundTrip(req)
	assert.Nil(t, res)
	assert.EqualError(t, err, "gent live tests: Google model APIs use local fixtures only")
	assert.Equal(t, []string{first}, calls)
}

// A task can override the model after selecting a non-Google adapter. Use an in-memory
// transport to prove that the native request cannot reach the gateway in that case.
func TestGoogleModelOverrideAtGateway(t *testing.T) {
	const gateway = "https://gateway.test/v1"
	transport := New("openai", "default-model", googleScopeTransport(func(
		r *http.Request,
	) (*http.Response, error) {
		t.Error("the gateway received a request for a Google model")
		return nil, r.Body.Close()
	}))
	model := transport.Observe(models.NewResponses(&models.ResponsesConfig{
		Provider: "openai", BaseURL: gateway, APIKey: "fixture", Model: "default-model",
		HTTPClient: &http.Client{Transport: transport},
	}))
	req := gent.NewModelCallRequest([]*gent.ModelMessage{
		gent.TextParts(gent.ChatMessageTypeHuman, "Return the test value."),
	})
	req.Options.Model = "google/gemini-test"
	stream, err := model.GenerateContentStream(t.Context(), req)
	require.NoError(t, err)
	defer stream.Close()
	response, err := stream.Response()
	assert.Nil(t, response)
	const cause = "gent live tests: Google model APIs use local fixtures only"
	assert.EqualError(t, err, `Post "`+gateway+`/responses": `+cause)
}
