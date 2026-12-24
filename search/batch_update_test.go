package search

import (
	"context"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Compare all three public search paths. A correct fused result alone can hide
// a stale document if the other source supplies a better match.
func checkBatchCatalog(t *testing.T, p *syncFixture, docs map[string]string) {
	t.Helper()
	control := openPair(t, FlatIndexCacheConfig{})
	defer control.close(t)
	require.NoError(t, control.fused.Swap(t.Context(), docs))
	assert.Equal(t, control.flat.ChunkCount(), p.flat.ChunkCount())
	assert.Equal(t, matches(t, control.flat, "query"), matches(t, p.flat, "query"))
	for _, q := range []string{"rent", "visit", "extra"} {
		assert.Equal(t, matches(t, control.bleve, q), matches(t, p.bleve, q), q)
		assert.Equal(t, matches(t, control.fused, q), matches(t, p.fused, q), q)
	}
}

func TestBatchCatalog(t *testing.T) {
	type input struct {
		config FlatIndexCacheConfig
		cold   bool
	}
	type expected struct {
		docs, remaining map[string]string
		added, removed  IndexingStats
		work            indexingCalls
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	want := expected{
		docs: map[string]string{
			"a": "extra:new|visit", "b": "visit:now", "c": "rent", "d": "rent", "e": "extra",
		},
		remaining: map[string]string{"b": "visit:now", "c": "rent", "d": "rent"},
		added:     cacheStats(5, 2, 0, 6, 2),
		removed:   cacheStats(3, 3, 2, 3, 0),
		work: indexingCalls{
			documents: []string{"extra", "extra:new|visit", "visit:now"},
			tokens:    []string{"extra", "extra", "visit", "visit"},
			embedded:  []string{"extra", "visit"},
		},
	}
	tests := []testCase{
		{"memory", input{}, want},
		{"persistent", input{cacheConfig(t), false}, want},
		{"first write after restart", input{cacheConfig(t), true}, want},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cfg := t.Context(), tc.input.config
			p := openPair(t, cfg)
			reopen := func(load bool) {
				t.Helper()
				p.close(t)
				p = openPair(t, cfg)
				if load {
					checkLoad(t, p.fused, true)
					assert.Equal(t, indexingCalls{}, p.vec.calls)
					assert.Nil(t, p.lex.converted)
				}
			}
			require.NoError(t, p.fused.Sync(ctx, map[string]string{
				"a": "rent:old", "c": "rent", "d": "rent",
			}))
			if tc.input.cold {
				reopen(false)
			}
			p.lex.converted, p.vec.calls = nil, indexingCalls{}
			batches := 0
			p.vec.onBatch = func() { batches++ }
			// "c" is unchanged, "d" is absent from this update and "a" is replaced.
			err := p.fused.Add(ctx, map[string]string{
				"a": "extra:new|visit", "b": "visit:now", "c": "rent", "e": "extra",
			})
			require.NoError(t, err)
			slices.Sort(p.vec.calls.documents)
			slices.Sort(p.vec.calls.tokens)
			slices.Sort(p.vec.calls.embedded)
			slices.Sort(p.lex.converted)
			assert.Equal(t, tc.expected.work.documents, p.lex.converted)
			assert.Equal(t, tc.expected.work, p.vec.calls)
			assert.Equal(t, 1, batches)
			assert.Equal(t, tc.expected.added, p.flat.IndexingStats())
			assert.Equal(t, cacheStats(5, 2, 0, 0, 0), p.bleve.IndexingStats())
			checkBatchCatalog(t, p, tc.expected.docs)
			if cfg.Path != "" {
				reopen(true)
				checkBatchCatalog(t, p, tc.expected.docs)
				if tc.input.cold {
					reopen(false)
				}
			}

			p.lex.converted, p.vec.calls = nil, indexingCalls{}
			require.NoError(t, p.fused.Remove("e", "missing", "e", "a", "a"))
			assert.Nil(t, p.lex.converted)
			assert.Equal(t, indexingCalls{}, p.vec.calls)
			assert.Equal(t, tc.expected.removed, p.flat.IndexingStats())
			assert.Equal(t, cacheStats(3, 3, 2, 0, 0), p.bleve.IndexingStats())
			checkBatchCatalog(t, p, tc.expected.remaining)
			if cfg.Path != "" {
				reopen(true)
				checkBatchCatalog(t, p, tc.expected.remaining)
			}
			require.NoError(t, p.fused.Remove("e", "a"))
			require.NoError(t, p.fused.Add(ctx, nil))
			require.NoError(t, p.fused.Add(ctx, map[string]string{}))
			require.NoError(t, p.fused.Remove())
			checkBatchCatalog(t, p, tc.expected.remaining)
		})
	}
}

func TestBatchChunkBudget(t *testing.T) {
	type input struct{ edits map[string]string }
	type expected struct {
		err      error
		embedded []string
		docs     map[string]string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	initial := map[string]string{"a": "rent", "b": "visit|visit", "c": "rent"}
	tests := []testCase{
		{"transfer capacity", input{map[string]string{"a": "extra|visit", "b": "rent"}},
			expected{nil, []string{"extra"},
				map[string]string{"a": "extra|visit", "b": "rent", "c": "rent"}}},
		{"retain omitted", input{map[string]string{"a": "extra|rent", "b": "visit|visit"}},
			expected{ErrChunkLimitExceeded, nil, initial}},
		{"count all inserts", input{map[string]string{"b": "", "d": "rent|extra", "e": "extra"}},
			expected{ErrChunkLimitExceeded, nil, initial}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			probe := newCacheProbe()
			index := NewFlatIndex(probe, probe, WithMaxChunks(4))
			require.NoError(t, index.Sync(ctx, initial))
			probe.calls = indexingCalls{}
			err := index.Add(ctx, tc.input.edits)
			require.ErrorIs(t, err, tc.expected.err)
			assert.Equal(t, tc.expected.embedded, probe.calls.embedded)
			control := newCacheProbe()
			fresh := NewFlatIndex(control, control)
			require.NoError(t, fresh.Swap(ctx, tc.expected.docs))
			assert.Equal(t, fresh.ChunkCount(), index.ChunkCount())
			assert.Equal(t, matches(t, fresh, "query"), matches(t, index, "query"))
		})
	}
}

func TestRejectedBatch(t *testing.T) {
	type input struct{ failure string }
	type expected struct {
		err      error
		embedded []string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	embedded := []string{"extra", "visit"}
	tests := []testCase{
		{"conversion", input{"convert"}, expected{assert.AnError, nil}},
		{"embedding", input{"embed"}, expected{assert.AnError, embedded}},
		{"canceled during inference", input{"cancel"}, expected{context.Canceled, embedded}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := cacheConfig(t)
			p := openPair(t, cfg)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			docs := map[string]string{"a": "rent", "b": "rent:old"}
			require.NoError(t, p.fused.Add(ctx, docs))
			original := readCacheFile(t, cfg)
			keywords, vectors := p.bleve.IndexingStats(), p.flat.IndexingStats()
			p.vec.calls = indexingCalls{}
			switch tc.input.failure {
			case "convert":
				p.lex.fail = assert.AnError
			case "embed":
				p.vec.batchError = assert.AnError
			case "cancel":
				p.vec.onBatch = cancel
			}
			err := p.fused.Add(ctx, map[string]string{"a": "visit", "b": "extra", "c": "visit"})
			require.ErrorIs(t, err, tc.expected.err)
			slices.Sort(p.vec.calls.embedded)
			assert.Equal(t, tc.expected.embedded, p.vec.calls.embedded)
			assert.Equal(t, keywords, p.bleve.IndexingStats())
			assert.Equal(t, vectors, p.flat.IndexingStats())
			assert.Equal(t, original, readCacheFile(t, cfg))
			checkBatchCatalog(t, p, docs)
			p.close(t)
			p = openPair(t, cfg)
			checkLoad(t, p.fused, true)
			checkBatchCatalog(t, p, docs)
		})
	}
}
