package liveclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type tokenCost struct {
	input  int
	output int
}

func (c tokenCost) units(dimension string) int {
	switch dimension {
	case "requests":
		return 1
	case "input":
		return c.input
	case "output":
		return c.output
	default:
		if c.output > 0 && c.input > math.MaxInt-c.output {
			return math.MaxInt
		}
		return c.input + c.output
	}
}

type allowance struct {
	Remaining int
	Reset     time.Time
}

type charge struct {
	At     time.Time
	Input  int
	Output int
}

// The gate runs one process per provider at a time. Keep its last admission and remaining quotas
// between feature processes. Parallel tests within a process share the same mutex and state.
type schedule struct {
	Last        time.Time
	RetryAfter  time.Time
	HeaderRPM   int
	TokenLimits map[string]int
	Windows     map[string]allowance
	Charges     []charge
}

type pacer struct {
	mu       sync.Mutex
	schedule schedule
	rpm, tpm int
	path     string
}

var schedules = struct {
	sync.Mutex
	providers map[string]*pacer
}{providers: make(map[string]*pacer)}

func sharedPacer(provider, dir string) (*pacer, error) {
	schedules.Lock()
	defer schedules.Unlock()
	key := dir + "/" + provider
	if p := schedules.providers[key]; p != nil {
		return p, nil
	}
	prefix := "GENT_TEST_" + strings.ToUpper(strings.ReplaceAll(provider, ".", "")) + "_"
	rpm, err := rateSetting(prefix+"RPM", 120)
	if err != nil {
		return nil, err
	}
	tpm, err := rateSetting(prefix+"TPM", 0)
	if err != nil {
		return nil, err
	}
	p := &pacer{rpm: rpm, tpm: tpm}
	if dir != "" {
		p.path = filepath.Join(dir, provider+".quota.json")
		data, err := os.ReadFile(p.path)
		if err == nil {
			if err := json.Unmarshal(data, &p.schedule); err != nil {
				return nil, fmt.Errorf("read live quota for %s: %w", provider, err)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	schedules.providers[key] = p
	return p, nil
}

func rateSetting(key string, fallback int) (int, error) {
	value := os.Getenv(key)
	if value == "" {
		return fallback, nil
	}
	n, err := strconv.ParseInt(value, 10, 32)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", key)
	}
	return int(n), nil
}

func (p *pacer) save() error {
	if p.path == "" {
		return nil
	}
	data, err := json.Marshal(&p.schedule)
	if err != nil {
		return err
	}
	if err := os.WriteFile(p.path+".tmp", data, 0600); err != nil {
		return err
	}
	return os.Rename(p.path+".tmp", p.path)
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// Admit under the lock, then release it before network I/O. A waiting caller checks again because
// another response can extend a cooldown or another test can spend the available quota.
func (p *pacer) wait(ctx context.Context, cost tokenCost) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		p.mu.Lock()
		until, err := p.admit(time.Now(), cost)
		p.mu.Unlock()
		if err != nil || until.IsZero() {
			return err
		}
		if deadline, ok := ctx.Deadline(); ok && !until.Before(deadline) {
			return context.DeadlineExceeded
		}
		timer := time.NewTimer(time.Until(until))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (p *pacer) admit(now time.Time, cost tokenCost) (time.Time, error) {
	s := &p.schedule
	rpm := p.rpm
	if s.HeaderRPM > 0 {
		rpm = min(rpm, s.HeaderRPM)
	}
	gap := (time.Minute-1)/time.Duration(rpm) + 1
	until := later(s.Last.Add(gap), s.RetryAfter)
	for name, window := range s.Windows {
		if !now.Before(window.Reset) {
			delete(s.Windows, name)
		} else if window.Remaining < cost.units(name) {
			until = later(until, window.Reset)
		}
	}
	for len(s.Charges) > 0 && !s.Charges[0].At.Add(time.Minute).After(now) {
		s.Charges = s.Charges[1:]
	}
	for _, name := range []string{"tokens", "project", "input", "output"} {
		limit := s.TokenLimits[name]
		if name == "tokens" {
			limit = lowerLimit(limit, p.tpm)
		}
		if limit == 0 {
			continue
		}
		units := cost.units(name)
		if units > limit {
			return time.Time{}, fmt.Errorf("live request reserves %d %s, above per-minute limit %d",
				units, name, limit)
		}
		until = later(until, s.tokenReset(name, limit-units))
	}
	if until.After(now) {
		return until, nil
	}
	s.Last = now
	for name, window := range s.Windows {
		window.Remaining -= cost.units(name)
		s.Windows[name] = window
	}
	if cost.input > 0 || cost.output > 0 {
		// The first response can reveal a quota. Include requests already sent in that minute.
		s.Charges = append(s.Charges, charge{now, cost.input, cost.output})
	}
	return time.Time{}, p.save()
}

func lowerLimit(a, b int) int {
	if a == 0 || b > 0 && b < a {
		return b
	}
	return a
}

func (s *schedule) tokenReset(name string, room int) time.Time {
	for i := len(s.Charges) - 1; i >= 0; i-- {
		c := s.Charges[i]
		room -= (tokenCost{c.Input, c.Output}).units(name)
		if room < 0 {
			return c.At.Add(time.Minute)
		}
	}
	return time.Time{}
}

// Header names identify separate budgets. A project or input-token limit can be lower than the
// model's total token limit. A late response must not give back quota already spent by a peer.
var quotaHeaders = []struct{ name, pattern string }{
	{"requests", "x-ratelimit-%s-requests"},
	{"tokens", "x-ratelimit-%s-tokens"},
	{"project", "x-ratelimit-%s-project-tokens"},
	{"requests", "anthropic-ratelimit-requests-%s"},
	{"tokens", "anthropic-ratelimit-tokens-%s"},
	{"input", "anthropic-ratelimit-input-tokens-%s"},
	{"output", "anthropic-ratelimit-output-tokens-%s"},
}

func (p *pacer) observe(status int, headers http.Header) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.update(time.Now(), status, headers)
	return p.save()
}

func (p *pacer) update(now time.Time, status int, headers http.Header) {
	s := &p.schedule
	if status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable {
		value := headers.Get("Retry-After")
		delay, err := strconv.ParseUint(value, 10, 32)
		if err == nil {
			s.RetryAfter = later(s.RetryAfter, now.Add(time.Duration(delay)*time.Second))
		} else if at, err := http.ParseTime(value); err == nil {
			s.RetryAfter = later(s.RetryAfter, at)
		}
	}
	for _, h := range quotaHeaders {
		limit, err := strconv.ParseInt(headers.Get(fmt.Sprintf(h.pattern, "limit")), 10, 32)
		if err == nil && limit > 0 {
			if h.name == "requests" {
				s.HeaderRPM = lowerLimit(s.HeaderRPM, int(limit))
			} else {
				if s.TokenLimits == nil {
					s.TokenLimits = map[string]int{}
				}
				s.TokenLimits[h.name] = lowerLimit(s.TokenLimits[h.name], int(limit))
			}
		}
		n, err := strconv.Atoi(headers.Get(fmt.Sprintf(h.pattern, "remaining")))
		if err != nil || n < 0 {
			continue
		}
		value := headers.Get(fmt.Sprintf(h.pattern, "reset"))
		old := s.Windows[h.name]
		reset := allowanceReset(now, value, old, n)
		if !reset.After(now) {
			continue
		}
		if s.Windows == nil {
			s.Windows = make(map[string]allowance)
		}
		if old.Reset.After(now) {
			n = min(n, old.Remaining)
		}
		s.Windows[h.name] = allowance{n, later(reset, old.Reset)}
	}
}

func allowanceReset(now time.Time, value string, old allowance, remaining int) time.Time {
	if value == "" {
		// xAI can report remaining tokens without a reset. Keep a conservative minute window.
		// An unchanged report must not extend that window on every successful response.
		if old.Reset.After(now) && remaining >= old.Remaining {
			return old.Reset
		}
		return now.Add(time.Minute)
	}
	if at, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return at
	}
	if delay, err := time.ParseDuration(value); err == nil {
		return now.Add(delay)
	}
	return time.Time{}
}
