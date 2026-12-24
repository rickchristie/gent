package search

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Exercise real writer contention, including a second operation that could publish
// stale state if it ran ahead of the first writer.
func TestFusedSearchDuringPreparation(t *testing.T) {
	type input struct{ op indexOperation }
	type expected struct {
		results []SearchResult
		waiting error
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	before := expected{[]SearchResult{{Id: "prior", Score: 1, Snippet: "after",
		Metadata: map[string]any{
			"flat_raw": 1.0, "flat_normalized": 1.0, "flat_weighted": 1.0,
		}}}, context.DeadlineExceeded}
	tests := []testCase{
		{"add", input{addDocuments}, before},
		{"swap", input{swapCatalog}, before},
		{"sync", input{syncCatalog}, before},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			idx, model, release := newHeldFusedIndex(t)
			ctx := t.Context()
			require.NoError(t, idx.Add(ctx, map[string]string{"prior": "after"}))
			done := make(chan error, 1)
			go func() {
				docs := map[string]string{"held": "held document"}
				switch tc.input.op {
				case addDocuments:
					docs["prior"] = "held document"
					done <- idx.Add(ctx, docs)
				case swapCatalog:
					done <- idx.Swap(ctx, docs)
				case syncCatalog:
					done <- idx.Sync(ctx, docs)
				}
			}()
			select {
			case <-model.entered:
			case <-time.After(2 * time.Second):
				t.Fatal("writer did not start embedding")
			}
			read, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			results, err := idx.Search(read, "query", 10)
			require.NoError(t, err)
			assert.Equal(t, tc.expected.results, results)
			wait, stop := context.WithTimeout(ctx, 50*time.Millisecond)
			defer stop()
			assert.ErrorIs(t, idx.Sync(wait, map[string]string{}), tc.expected.waiting)
			latest := make(chan error, 1)
			go func() { latest <- idx.Sync(ctx, map[string]string{"prior": "after"}) }()
			release()
			require.NoError(t, <-done)
			require.NoError(t, <-latest)
			assert.Equal(t, tc.expected.results, matches(t, idx, "query"))
		})
	}
}

type heldPublisher struct {
	mockSearchIndex
	entered chan struct{}
	release chan struct{}
}

func (p *heldPublisher) Swap(ctx context.Context, _ map[string]string) error {
	close(p.entered)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-p.release:
		return nil
	}
}

func TestFusedCanceledReaderDuringPublication(t *testing.T) {
	publisher := &heldPublisher{entered: make(chan struct{}), release: make(chan struct{})}
	index := NewFusedIndex(&WeightedLinearFuser{},
		map[string]SearchIndex[string]{"db": publisher}, nil)
	done := make(chan error, 1)
	go func() { done <- index.Sync(t.Context(), map[string]string{}) }()
	select {
	case <-publisher.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("third-party writer did not start")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	got, err := index.Search(ctx, "query", 10)
	assert.Nil(t, got)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	close(publisher.release)
	require.NoError(t, <-done)
}

type customSyncIndex struct {
	mockSearchIndex
	docs map[string]string
	err  error
}

func (s *customSyncIndex) Load(context.Context) (bool, error) { return true, nil }
func (s *customSyncIndex) Sync(_ context.Context, docs map[string]string) error {
	if s.err != nil {
		return s.err
	}
	s.docs = docs
	return nil
}

func TestFusedCustomSync(t *testing.T) {
	custom := &customSyncIndex{err: errors.New("cannot persist")}
	legacy := &mockSearchIndex{}
	idx := NewFusedIndex(&WeightedLinearFuser{},
		map[string]SearchIndex[string]{"db": custom, "legacy": legacy}, nil)
	checkLoad(t, idx, false)
	docs := map[string]string{"a": "value"}
	err := idx.Sync(t.Context(), docs)
	assert.ErrorIs(t, err, custom.err)
	assert.EqualError(t, err, "search: sync on db failed: cannot persist")
	custom.err = nil
	require.NoError(t, idx.Sync(t.Context(), docs))
	assert.Equal(t, &customSyncIndex{docs: docs}, custom)
	assert.Equal(t, &mockSearchIndex{swapCalls: 1}, legacy)
}

func TestSyncWithoutFingerprint(t *testing.T) {
	ctx := t.Context()
	cfg := cacheConfig(t)
	p := newCacheProbe()
	// Hide the optional method from both adapters.
	var lexical BleveAdapter[string] = &testBleveAdapter{}
	bleve, err := NewBleveIndex(lexical, WithBlevePersistentCache(BleveCacheConfig{cfg.Path, "one"}))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, bleve.Close()) })
	flat := NewFlatIndex(&singleChunkAdapter{}, p, WithPersistentCache(openTestCache(t, cfg)))
	pair := NewFusedIndex(&WeightedLinearFuser{},
		map[string]SearchIndex[string]{"words": bleve, "vectors": flat}, nil)
	docs := map[string]string{"a": "rent", "b": "visit"}
	require.NoError(t, pair.Sync(ctx, docs))
	delete(docs, "b")
	p.calls = indexingCalls{}
	require.NoError(t, pair.Sync(ctx, docs))
	assert.Equal(t, cacheStats(1, 0, 1, 1, 0), flat.IndexingStats())
	assert.Equal(t, IndexingStats{TotalDocuments: 1, ProcessedDocuments: 1, RemovedDocuments: 1},
		bleve.IndexingStats())
	assert.Nil(t, p.calls.embedded)
	assert.Empty(t, matches(t, bleve, "visit"))
	assert.Equal(t, []SearchResult{{Id: "a", Snippet: "rent", Score: 0.25}}, matches(t, flat, "query"))
}
