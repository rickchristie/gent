package search

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The first field of each passage is the exact embedding input. The rest is
// presentation data. Changing only the latter must refresh the visible location.
type cacheProbe struct {
	*mockEmbedder
	calls      indexingCalls
	batchError error
	onBatch    func()
	offset     int
}

type indexingCalls struct {
	documents []string
	tokens    []string
	embedded  []string
}

func newCacheProbe() *cacheProbe {
	return &cacheProbe{mockEmbedder: newMockEmbedder(map[string][]float32{
		"rent": {1, 0, 0}, "visit": {0, 1, 0}, "extra": {0, 0, 1},
		"query": {0.25, 1, 0.5},
	})}
}

func (*cacheProbe) Fingerprint(doc string) [32]byte { return sha256.Sum256([]byte(doc)) }

func (p *cacheProbe) Chunks(doc string, counter TokenCounter, _ int) ([]Chunk, error) {
	p.calls.documents = append(p.calls.documents, doc)
	if doc == "" {
		return nil, nil
	}
	var chunks []Chunk
	for _, part := range strings.Split(doc, "|") {
		text, snippet, _ := strings.Cut(part, ":")
		counter.TokenCount(text)
		chunk := Chunk{Text: text, Snippet: snippet}
		if snippet != "" {
			p.offset = strings.Index(doc, snippet)
			chunk.SnippetOffset = &p.offset
		}
		chunks = append(chunks, chunk)
	}
	return chunks, nil
}

func (p *cacheProbe) TokenCount(text string) int {
	p.calls.tokens = append(p.calls.tokens, text)
	return len(text)
}

func (p *cacheProbe) EmbedTextBatch(ctx context.Context, texts []string) ([][]float32, error) {
	p.calls.embedded = append(p.calls.embedded, texts...)
	if p.onBatch != nil {
		p.onBatch()
	}
	if p.batchError != nil {
		return nil, p.batchError
	}
	return p.mockEmbedder.EmbedTextBatch(ctx, texts)
}

func cacheConfig(t testing.TB) FlatIndexCacheConfig {
	t.Helper()
	return FlatIndexCacheConfig{
		Path: filepath.Join(t.TempDir(), "catalog"), EmbeddingVersion: "test-1",
		ChunkingVersion: "passages-1",
	}
}

func openTestCache(t testing.TB, config FlatIndexCacheConfig) *FlatIndexCache {
	t.Helper()
	cache, err := OpenFlatIndexCache(config)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, cache.Close()) })
	return cache
}

func cacheStats(docs, hits, removed, chunks, computed int) IndexingStats {
	return IndexingStats{
		TotalDocuments: docs, ReusedDocuments: hits, ProcessedDocuments: docs - hits,
		RemovedDocuments: removed, TotalChunks: chunks, ReusedEmbeddings: chunks - computed,
		ComputedEmbeddings: computed,
	}
}

func TestFlatCacheCatalog(t *testing.T) {
	type input struct {
		docs    map[string]string
		restart bool
	}
	type expected struct {
		stats IndexingStats
		calls indexingCalls
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}

	original := map[string]string{"a": "rent|visit:old", "b": "extra", "empty": ""}
	edited := map[string]string{"a": "changed|visit:updated", "b": "extra", "empty": ""}
	removed := map[string]string{"a": "changed|visit:updated"}
	more := map[string]string{"a": "changed|visit:updated", "c": "visit|new|new|extra"}
	all := []string{"extra", "rent", "visit"}
	tests := []testCase{
		{"first build", input{original, false}, expected{cacheStats(3, 0, 0, 3, 3),
			indexingCalls{[]string{"", "extra", "rent|visit:old"}, all, all}}},
		{"new instance", input{original, false}, expected{stats: cacheStats(3, 3, 0, 3, 0)}},
		{"from disk", input{original, true}, expected{stats: cacheStats(3, 3, 0, 3, 0)}},
		{"edit", input{edited, false}, expected{cacheStats(3, 2, 0, 3, 1),
			indexingCalls{[]string{edited["a"]}, []string{"changed", "visit"}, []string{"changed"}}}},
		{"remove", input{removed, true}, expected{stats: cacheStats(1, 1, 2, 2, 0)}},
		{"add and reuse", input{more, true}, expected{cacheStats(2, 1, 0, 6, 2),
			indexingCalls{[]string{more["c"]}, []string{"extra", "new", "new", "visit"},
				[]string{"extra", "new"}}}},
		{"reopen", input{more, true}, expected{stats: cacheStats(2, 2, 0, 6, 0)}},
		{"empty", input{nil, false}, expected{stats: cacheStats(0, 0, 2, 0, 0)}},
		{"pruned", input{original, true}, expected{cacheStats(3, 0, 0, 3, 3),
			indexingCalls{[]string{"", "extra", "rent|visit:old"}, all, all}}},
	}
	config := cacheConfig(t)
	cache := openTestCache(t, config)
	ctx := t.Context()
	for _, tc := range tests {
		// This table models one catalog over consecutive refreshes.
		t.Log(tc.name)
		if tc.input.restart {
			require.NoError(t, cache.Close())
			cache = openTestCache(t, config)
		}
		probe := newCacheProbe()
		index := NewFlatIndex(probe, probe, WithPersistentCache(cache), WithMaxChunks(6))
		fused := testCacheFused(index)
		require.NoError(t, fused.Swap(ctx, tc.input.docs))
		slices.Sort(probe.calls.documents)
		slices.Sort(probe.calls.tokens)
		slices.Sort(probe.calls.embedded)
		assert.Equal(t, tc.expected, expected{index.IndexingStats(), probe.calls})
		assert.Equal(t, tc.expected.stats.TotalChunks, index.ChunkCount())

		fresh := newCacheProbe()
		control := testCacheFused(NewFlatIndex(fresh, fresh))
		require.NoError(t, control.Swap(ctx, tc.input.docs))
		want, err := control.Search(ctx, "query", 0)
		require.NoError(t, err)
		got, err := fused.Search(ctx, "query", 0)
		require.NoError(t, err)
		assert.Equal(t, want, got)
		assert.Equal(t, tc.expected.calls, probe.calls)
	}
	require.NoError(t, cache.Close())
}

func testCacheFused(index *FlatIndex[string]) *FusedIndex[string] {
	return NewFusedIndex(&WeightedLinearFuser{Weights: map[string]float64{"flat": 1}},
		map[string]SearchIndex[string]{"flat": index}, nil)
}

func TestFlatCacheCompatibility(t *testing.T) {
	type input struct {
		chunking, embedding string
		maxTokens           int
		withoutFingerprint  bool
	}
	type expected struct {
		stats IndexingStats
		calls indexingCalls
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	text := []string{"rent"}
	cold := expected{cacheStats(1, 0, 0, 1, 1), indexingCalls{text, text, text}}
	rechunk := expected{cacheStats(1, 0, 0, 1, 0), indexingCalls{text, text, nil}}
	tests := []testCase{
		{"new model", input{"passages-1", "test-2", 512, false}, cold},
		{"new tokenizer limit", input{"passages-1", "test-1", 1024, false}, cold},
		{"new chunking", input{"passages-2", "test-1", 512, false}, rechunk},
		{"no fingerprint", input{"passages-1", "test-1", 512, true}, rechunk},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			config := cacheConfig(t)
			docs := map[string]string{"a": "rent"}
			seed := openTestCache(t, config)
			p := newCacheProbe()
			require.NoError(t, NewFlatIndex(p, p, WithPersistentCache(seed)).Swap(t.Context(), docs))
			require.NoError(t, seed.Close())
			config.ChunkingVersion = tc.input.chunking
			config.EmbeddingVersion = tc.input.embedding
			cache := openTestCache(t, config)
			probe := newCacheProbe()
			var adapter ChunkAdapter[string] = probe
			if tc.input.withoutFingerprint {
				adapter = struct{ ChunkAdapter[string] }{probe}
			}
			model := &cacheModel{probe, tc.input.maxTokens}
			index := NewFlatIndex(adapter, model, WithPersistentCache(cache))
			require.NoError(t, index.Swap(t.Context(), docs))
			assert.Equal(t, tc.expected, expected{index.IndexingStats(), probe.calls})
		})
	}
}

type cacheModel struct {
	*cacheProbe
	tokens int
}

func (m *cacheModel) MaxTokens() int { return m.tokens }

func TestFlatCacheCatalogLimit(t *testing.T) {
	ctx := t.Context()
	config := cacheConfig(t)
	cache := openTestCache(t, config)
	probe := newCacheProbe()
	flat := NewFlatIndex(probe, probe, WithPersistentCache(cache), WithMaxChunks(2))
	other := &mockSearchIndex{}
	fused := NewFusedIndex(&WeightedLinearFuser{}, map[string]SearchIndex[string]{
		"flat": flat, "keyword": other,
	}, nil)
	docs := map[string]string{"a": "rent|rent"}
	require.NoError(t, fused.Swap(ctx, docs))
	assert.Equal(t, cacheStats(1, 0, 0, 2, 1), flat.IndexingStats())
	probe.calls = indexingCalls{}
	err := fused.Swap(ctx, map[string]string{"a": "rent|rent", "b": "new"})
	assert.ErrorIs(t, err, ErrChunkLimitExceeded)
	assert.EqualError(t, err, "search: swap on flat failed: search: chunk limit exceeded: maximum 2")
	assert.Equal(t, indexingCalls{[]string{"new"}, []string{"new"}, nil}, probe.calls)
	assert.Equal(t, 1, other.swapCalls)
	assert.Equal(t, cacheStats(1, 0, 0, 2, 1), flat.IndexingStats())
	got, err := flat.Search(ctx, "query", 0)
	require.NoError(t, err)
	assert.Equal(t, []SearchResult{{Id: "a", Snippet: "rent", Score: 0.25}}, got)

	require.NoError(t, cache.Close())
	cache = openTestCache(t, config)
	small := NewFlatIndex(probe, probe, WithPersistentCache(cache), WithMaxChunks(1))
	probe.calls = indexingCalls{}
	assert.ErrorIs(t, small.Swap(ctx, docs), ErrChunkLimitExceeded)
	assert.Equal(t, indexingCalls{}, probe.calls)
	assert.Equal(t, IndexingStats{}, small.IndexingStats())
}

func TestFlatCacheAdapterWithoutFingerprint(t *testing.T) {
	config := cacheConfig(t)
	cache := openTestCache(t, config)
	p := newCacheProbe()
	adapter := struct{ ChunkAdapter[string] }{p}
	index := NewFlatIndex(adapter, p, WithPersistentCache(cache))
	docs := map[string]string{"a": "visit:old"}
	ctx := t.Context()
	require.NoError(t, index.Swap(ctx, docs))
	old, err := os.Stat(filepath.Join(config.Path, cacheFileName))
	require.NoError(t, err)
	require.NoError(t, index.Swap(ctx, docs))
	assert.Equal(t, cacheStats(1, 0, 0, 1, 0), index.IndexingStats())
	same, err := os.Stat(filepath.Join(config.Path, cacheFileName))
	require.NoError(t, err)
	assert.True(t, os.SameFile(old, same))

	docs["a"] = "visit:new"
	require.NoError(t, index.Swap(ctx, docs))
	assert.Equal(t, cacheStats(1, 0, 0, 1, 0), index.IndexingStats())
	got, err := index.Search(ctx, "query", 1)
	require.NoError(t, err)
	assert.Equal(t, []SearchResult{{
		Id: "a", Snippet: "new", Score: 1, SnippetLocation: &SnippetLocation{Start: 6},
	}}, got)
	require.NoError(t, cache.Close())
	cache = openTestCache(t, config)
	index = NewFlatIndex(adapter, p, WithPersistentCache(cache))
	require.NoError(t, index.Swap(ctx, docs))
	assert.Equal(t, cacheStats(1, 0, 0, 1, 0), index.IndexingStats())
	current, err := os.Stat(filepath.Join(config.Path, cacheFileName))
	require.NoError(t, err)
	assert.False(t, os.SameFile(old, current))
	assert.Equal(t, indexingCalls{
		documents: []string{"visit:old", "visit:old", "visit:new", "visit:new"},
		tokens:    []string{"visit", "visit", "visit", "visit"}, embedded: []string{"visit"},
	}, p.calls)
}

func TestFlatCacheHundredChunks(t *testing.T) {
	config := cacheConfig(t)
	p := newCacheProbe()
	cache := openTestCache(t, config)
	index := NewFlatIndex(p, p, WithPersistentCache(cache))
	parts := make([]string, 100)
	for i := range parts {
		parts[i] = strconv.Itoa(i)
	}
	docs := map[string]string{"a": strings.Join(parts, "|")}
	require.NoError(t, index.Swap(t.Context(), docs))
	assert.Equal(t, cacheStats(1, 0, 0, 100, 100), index.IndexingStats())

	parts[33] = "Updated"
	docs["a"] = strings.Join(parts, "|")
	p.calls = indexingCalls{}
	require.NoError(t, index.Swap(t.Context(), docs))
	assert.Equal(t, cacheStats(1, 0, 0, 100, 1), index.IndexingStats())
	assert.Equal(t, indexingCalls{[]string{docs["a"]}, parts, []string{"Updated"}}, p.calls)
}

func TestFlatCacheDimensions(t *testing.T) {
	config := cacheConfig(t)
	docs := map[string]string{"a": "rent"}
	p := newCacheProbe()
	cache := openTestCache(t, config)
	require.NoError(t, NewFlatIndex(p, p, WithPersistentCache(cache)).Swap(t.Context(), docs))
	model := newShapeTestEmbedder([][]float32{{0.5, 1}}, []float32{1, 0}, 2)
	index := NewFlatIndex(p, model, WithPersistentCache(cache))
	require.NoError(t, index.Swap(t.Context(), docs))
	assert.Equal(t, cacheStats(1, 0, 0, 1, 1), index.IndexingStats())
	got, err := index.Search(t.Context(), "query", 1)
	require.NoError(t, err)
	assert.Equal(t, []SearchResult{{Id: "a", Score: 0.5, Snippet: "rent"}}, got)
}

func TestFlatCacheRequiresIdentity(t *testing.T) {
	type input struct {
		persistent bool
	}
	type expected struct {
		warning string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	tests := []testCase{
		{"no persistence", input{}, expected{}},
		{"unidentified model", input{true}, expected{
			"search: cache EmbeddingVersion required for custom embedder or PostProcess"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			config := cacheConfig(t)
			config.EmbeddingVersion = ""
			var opts []FlatOption
			if tc.input.persistent {
				opts = append(opts, WithPersistentCache(openTestCache(t, config)))
			}
			p := newCacheProbe()
			index := NewFlatIndex(p, p, opts...)
			for range 2 {
				p.calls = indexingCalls{}
				require.NoError(t, index.Swap(t.Context(), map[string]string{"a": "rent|rent"}))
				assert.Equal(t, indexingCalls{[]string{"rent|rent"},
					[]string{"rent", "rent"}, []string{"rent", "rent"}}, p.calls)
				want := cacheStats(1, 0, 0, 2, 2)
				if tc.expected.warning != "" {
					want.CacheError = errors.New(tc.expected.warning)
				}
				assert.Equal(t, want, index.IndexingStats())
			}
			assert.NoFileExists(t, filepath.Join(config.Path, cacheFileName))
		})
	}
}
