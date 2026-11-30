package liveclient

import (
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// GoogleFixtureKey is a fixed placeholder. Tests must never supply a real Gemini key.
const GoogleFixtureKey = "fixture"

// NewFixture binds a test client to the HTTP server the test started. A configured loopback
// endpoint alone is insufficient: it could be a proxy that sends calls to a live provider.
func NewFixture(provider, model, origin string) (*Client, error) {
	u, err := url.Parse(origin)
	if err == nil && u.Scheme == "http" && u.User == nil && origin == "http://"+u.Host {
		ip, ipErr := netip.ParseAddr(u.Hostname())
		port, portErr := strconv.ParseUint(u.Port(), 10, 16)
		if ipErr == nil && ip.Unmap().IsLoopback() && portErr == nil && port > 0 {
			client := New(provider, model, nil)
			client.fixtureHost = u.Host
			return client, nil
		}
	}
	return nil, errors.New("gent tests: fixture requires an HTTP origin with a loopback IP and port")
}

// Check each physical request before I/O, including redirects, OAuth, media, and catalog lookups.
// A personal Google account is at risk even if the caller selected another provider or a proxy.
func (c *Client) checkDestination(r *http.Request, model string) error {
	keys := r.Header.Values("X-Goog-Api-Key")
	google := c.provider == "gemini" || c.provider == "vertexai" || IsGeminiModel(model) ||
		IsGeminiModel(c.model)
	if c.fixtureHost != "" {
		if r.URL.Scheme != "http" || r.URL.Host != c.fixtureHost || r.URL.User != nil ||
			(r.Host != "" && r.Host != c.fixtureHost) {
			return errors.New("gent tests: request left its local HTTP fixture")
		}
		if google || len(keys) != 0 {
			auth := r.Header.Values("Authorization")
			query := r.URL.Query()
			if (len(keys) != 0 && (len(keys) != 1 || keys[0] != GoogleFixtureKey)) ||
				(len(auth) != 0 && (len(auth) != 1 || auth[0] != "Bearer "+GoogleFixtureKey)) ||
				query.Has("key") || query.Has("access_token") {
				return errors.New("gent tests: Google fixtures accept only synthetic credentials")
			}
		}
		return nil
	}
	host := strings.TrimSuffix(strings.ToLower(r.URL.Hostname()), ".")
	if google || len(keys) != 0 || isGoogleService(host) {
		return errors.New("gent live tests: Google model APIs use local fixtures only")
	}
	return nil
}

func isGoogleService(host string) bool {
	for _, domain := range []string{"googleapis.com", "googleapis.cn", "google.com", "google.internal",
		"aiplatform.goog", "vertexai.goog"} {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return host == "metadata.goog" || host == "169.254.169.254" || host == "fd20:ce::254"
}

// IsGeminiModel also accepts qualified gateway and Vertex resource names.
func IsGeminiModel(model string) bool {
	model = strings.ToLower(strings.TrimSpace(model))
	model = model[strings.LastIndexByte(model, '/')+1:]
	return model == "gemini" || strings.HasPrefix(model, "gemini-")
}
