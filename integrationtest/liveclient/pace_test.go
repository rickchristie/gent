package liveclient

import (
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestProviderQuota(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	type input struct {
		status  int
		headers map[string]string
		tpm     int
		next    tokenCost
	}
	type expected struct {
		delay time.Duration
		err   string
	}
	type scenario struct {
		name string
		input
		expected
	}
	const second = time.Second
	cases := []scenario{
		{"default spacing", input{}, expected{second / 2, ""}},
		{"retry seconds", input{status: 429, headers: map[string]string{"Retry-After": "7"}},
			expected{7 * second, ""}},
		{"retry date", input{status: 503, headers: map[string]string{
			"Retry-After": now.Add(8 * second).Format(http.TimeFormat)}}, expected{8 * second, ""}},
		{"ordinary error", input{status: 403, headers: map[string]string{"Retry-After": "7"}},
			expected{second / 2, ""}},
		{"invalid hint", input{status: 429, headers: map[string]string{"Retry-After": "invalid"}},
			expected{second / 2, ""}},
		{"advertised RPM", input{headers: map[string]string{"x-ratelimit-limit-requests": "10"}},
			expected{6 * second, ""}},
		{"xAI tokens without reset", input{next: tokenCost{8, 3}, headers: map[string]string{
			"x-ratelimit-limit-tokens": "100", "x-ratelimit-remaining-tokens": "10"}},
			expected{time.Minute, ""}},
		{"advertised TPM includes earlier requests", input{next: tokenCost{10, 1},
			headers: map[string]string{"x-ratelimit-limit-tokens": "40"}}, expected{time.Minute, ""}},
		{"advertised input and output limits", input{next: tokenCost{10, 5}, headers: map[string]string{
			"anthropic-ratelimit-input-tokens-limit":  "700",
			"anthropic-ratelimit-output-tokens-limit": "20"}},
			expected{time.Minute, ""}},
		{"requests exhausted", input{headers: map[string]string{"x-ratelimit-remaining-requests": "0",
			"x-ratelimit-reset-requests": "2.5s"}}, expected{2500 * time.Millisecond, ""}},
		{"project token budget", input{next: tokenCost{8, 3}, headers: map[string]string{
			"x-ratelimit-remaining-tokens": "100", "x-ratelimit-reset-tokens": "2s",
			"x-ratelimit-remaining-project-tokens": "10", "x-ratelimit-reset-project-tokens": "4s"}},
			expected{4 * second, ""}},
		{"separate input and output budgets", input{next: tokenCost{8, 5},
			headers: map[string]string{"anthropic-ratelimit-input-tokens-remaining": "7",
				"anthropic-ratelimit-input-tokens-reset":      now.Add(3 * second).Format(time.RFC3339),
				"anthropic-ratelimit-output-tokens-remaining": "4",
				"anthropic-ratelimit-output-tokens-reset":     now.Add(5 * second).Format(time.RFC3339)}},
			expected{5 * second, ""}},
		{"last token fits", input{tpm: 64, next: tokenCost{30, 2}}, expected{second / 2, ""}},
		{"rolling TPM", input{tpm: 64, next: tokenCost{30, 3}}, expected{time.Minute, ""}},
		{"body and output exceed the largest token budget",
			input{tpm: 64, next: tokenCost{math.MaxInt, 1}},
			expected{err: "live request reserves 9223372036854775807 tokens, above per-minute limit 64"}},
		{"request exceeds TPM", input{tpm: 64, next: tokenCost{64, 1}},
			expected{err: "live request reserves 65 tokens, above per-minute limit 64"}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			p := pacer{rpm: 120, tpm: test.tpm}
			until, err := p.admit(now, tokenCost{16, 16})
			if !assert.NoError(t, err) || !assert.Equal(t, time.Time{}, until) {
				return
			}
			headers := http.Header{}
			for k, v := range test.headers {
				headers.Set(k, v)
			}
			p.update(now, test.status, headers)
			until, err = p.admit(now, test.next)
			actual := expected{}
			if err != nil {
				actual.err = err.Error()
			} else {
				actual.delay = until.Sub(now)
			}
			assert.Equal(t, test.expected, actual)
			if err == nil {
				atReset, err := p.admit(until, test.next)
				assert.NoError(t, err)
				assert.Equal(t, time.Time{}, atReset)
			}
		})
	}
}
