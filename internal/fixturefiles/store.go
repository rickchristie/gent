// Package fixturefiles supplies a counting file store for tests of both core and public APIs.
package fixturefiles

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sync"
)

type Store[R any] struct {
	mu     sync.Mutex
	key    func(*R) string
	bodies map[string][]byte
	reads  []string
	writes []R
}

func New[R any](key func(*R) string) *Store[R] {
	return &Store[R]{key: key, bodies: make(map[string][]byte)}
}

func (s *Store[R]) Put(_ context.Context, ref *R, src io.Reader) error {
	body, err := io.ReadAll(src)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := s.key(ref)
	if old, exists := s.bodies[key]; exists && !bytes.Equal(old, body) {
		return fmt.Errorf("conflicting file %q", key)
	}
	s.writes = append(s.writes, *ref)
	s.bodies[key] = body
	return nil
}

func (s *Store[R]) Open(_ context.Context, ref *R) (io.ReadCloser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := s.key(ref)
	s.reads = append(s.reads, key)
	body, exists := s.bodies[key]
	if !exists {
		return nil, fmt.Errorf("missing file %q", key)
	}
	return io.NopCloser(bytes.NewReader(body)), nil
}

func (s *Store[R]) Reads() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.reads...)
}

// Writes returns a copy of the descriptors passed to successful Put calls in call order.
func (s *Store[R]) Writes() []R {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]R(nil), s.writes...)
}
