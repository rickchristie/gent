// Package liveclient restricts HTTP requests from Gent's automated provider tests.
package liveclient

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/rickchristie/gent"
)

// Client checks each destination before the test can open a connection or send a credential.
type Client struct {
	provider, model, fixtureHost string
	base                         http.RoundTripper
}

// New guards live requests. A nil base selects the standard HTTP transport.
func New(provider, model string, base http.RoundTripper) *Client {
	if base == nil {
		base = http.DefaultTransport
	}
	return &Client{provider: strings.ToLower(provider), model: model, base: base}
}

type selectedModelKey struct{ client *Client }

// RoundTrip checks every request, including redirects and token exchanges.
func (c *Client) RoundTrip(r *http.Request) (*http.Response, error) {
	model, _ := r.Context().Value(selectedModelKey{c}).(string)
	if err := c.checkDestination(r, model); err != nil {
		if r.Body != nil {
			err = errors.Join(err, r.Body.Close())
		}
		return nil, err
	}
	return c.base.RoundTrip(r)
}

// Adapter keeps the model identity that the Runner uses for native requests and recovery.
type Adapter interface {
	gent.Model
	ModelName() string
	Provider() string
}

type observedModel struct {
	Adapter
	client *Client
}

// Observe includes per-call model overrides in the destination check.
func (c *Client) Observe(model Adapter) gent.Model { return observedModel{model, c} }

func (m observedModel) GenerateContentStream(ctx context.Context, req *gent.ModelCallRequest) (
	gent.Stream, error,
) {
	if req.Options.Model != "" {
		ctx = context.WithValue(ctx, selectedModelKey{m.client}, req.Options.Model)
	}
	return m.Adapter.GenerateContentStream(ctx, req)
}
