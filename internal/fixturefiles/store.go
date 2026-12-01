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
	key    func(*R) [2]string
	bodies map[[2]string][]byte
	reads  [][2]string
}

func New[R any](key func(*R) [2]string) *Store[R] {
	return &Store[R]{key: key, bodies: make(map[[2]string][]byte)}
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

func (s *Store[R]) Reads() [][2]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([][2]string(nil), s.reads...)
}
