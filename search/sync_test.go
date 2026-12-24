package search

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/blevesearch/bleve/v2/mapping"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type lexicalProbe struct {
	testBleveAdapter
	converted []string
	analyzer  string
	fail      error
	cancel    context.CancelFunc
}

func (p *lexicalProbe) Mapping() mapping.IndexMapping {
	m := p.testBleveAdapter.Mapping().(*mapping.IndexMappingImpl)
	if p.analyzer != "" {
		m.DefaultMapping.Properties["content"].Fields[0].Analyzer = p.analyzer
	}
	return m
}

func (p *lexicalProbe) Fingerprint(doc string) [sha256.Size]byte {
	return sha256.Sum256([]byte(doc))
}

func (p *lexicalProbe) Convert(doc string) (any, error) {
	p.converted = append(p.converted, doc)
	if p.cancel != nil {
		p.cancel()
	}
	if p.fail != nil {
		return nil, p.fail
	}
	return p.testBleveAdapter.Convert(doc)
}

type syncFixture struct {
	lex   *lexicalProbe
	vec   *cacheProbe
	bleve *BleveIndex[string]
	flat  *FlatIndex[string]
	fused *FusedIndex[string]
	cache *FlatIndexCache
}

func openPair(t testing.TB, cfg FlatIndexCacheConfig) *syncFixture {
	t.Helper()
	p := &syncFixture{lex: &lexicalProbe{}, vec: newCacheProbe()}
	var options []BleveOption
	var vectors []FlatOption
	if cfg.Path != "" {
		options = append(options, WithBlevePersistentCache(BleveCacheConfig{cfg.Path, "mapping-v1"}))
		p.cache = openTestCache(t, cfg)
		vectors = append(vectors, WithPersistentCache(p.cache))
	}
	var err error
	p.bleve, err = NewBleveIndex[string](p.lex, options...)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, p.bleve.Close()) })
	p.flat = NewFlatIndex[string](p.vec, p.vec, vectors...)
	p.fused = NewFusedIndex(&WeightedLinearFuser{Weights: map[string]float64{"lex": 0.5, "vec": 0.5}},
		map[string]SearchIndex[string]{"lex": p.bleve, "vec": p.flat}, nil)
	return p
}

func (p *syncFixture) close(t testing.TB) {
	t.Helper()
	require.NoError(t, p.bleve.Close())
	if p.cache != nil {
		require.NoError(t, p.cache.Close())
	}
}

func checkLoad(t testing.TB, index LoadableIndex, want bool) {
	t.Helper()
	got, err := index.Load(t.Context())
	require.NoError(t, err)
	require.Equal(t, want, got)
}

func matches(t testing.TB, index SearchIndex[string], query string) []SearchResult {
	t.Helper()
	hits, err := index.Search(t.Context(), query, 20)
	require.NoError(t, err)
	return hits
}

func TestCatalogSync(t *testing.T) {
	type input struct{ docs map[string]string }
	type expected struct {
		lexical, semantic   IndexingStats
		converted, embedded []string
		matches             []SearchResult
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	original := map[string]string{"a": "rent", "b": "visit:now"}
	withEdit := map[string]string{"a": "rent", "b": "visit:then"}
	plus := map[string]string{"a": "rent", "b": "visit:then", "c": "visit"}
	first := SearchResult{Id: "a", Score: 0.25, Snippet: "rent"}
	second := SearchResult{Id: "b", Score: 1, Snippet: "now",
		SnippetLocation: &SnippetLocation{Start: 6}}
	after := SearchResult{Id: "b", Score: 1, Snippet: "then",
		SnippetLocation: &SnippetLocation{Start: 6}}
	third := SearchResult{Id: "c", Score: 1, Snippet: "visit"}
	lex := func(n, reused, removed int) IndexingStats {
		return IndexingStats{TotalDocuments: n, ProcessedDocuments: n - reused,
			ReusedDocuments: reused, RemovedDocuments: removed}
	}
	tests := []testCase{
		{"initial", input{original}, expected{lex(2, 0, 0), cacheStats(2, 0, 0, 2, 2),
			[]string{"rent", "visit:now"}, []string{"rent", "visit"}, []SearchResult{second, first}}},
		{"unchanged", input{original}, expected{lex(2, 2, 0), cacheStats(2, 2, 0, 2, 0),
			nil, nil, []SearchResult{second, first}}},
		{"edit snippet", input{withEdit}, expected{lex(2, 1, 0), cacheStats(2, 1, 0, 2, 0),
			[]string{"visit:then"}, nil, []SearchResult{after, first}}},
		{"insert duplicate input", input{plus}, expected{lex(3, 2, 0), cacheStats(3, 2, 0, 3, 0),
			[]string{"visit"}, nil, []SearchResult{after, third, first}}},
		{"remove", input{withEdit}, expected{lex(2, 2, 1), cacheStats(2, 2, 1, 2, 0),
			nil, nil, []SearchResult{after, first}}},
		{"mixed", input{map[string]string{"a": "extra", "c": "visit"}},
			expected{lex(2, 0, 1), cacheStats(2, 0, 1, 2, 1), []string{"extra", "visit"}, []string{"extra"},
				[]SearchResult{third, {Id: "a", Score: 0.5, Snippet: "extra"}}}},
		{"empty", input{map[string]string{}}, expected{lex(0, 0, 2), cacheStats(0, 0, 2, 0, 0),
			nil, nil, []SearchResult{}}},
	}
	for _, cfg := range []FlatIndexCacheConfig{{}, cacheConfig(t)} {
		pair := openPair(t, cfg)
		checkLoad(t, pair.fused, false)
		for _, tc := range tests {
			t.Log(tc.name, cfg.Path)
			pair.lex.converted = nil
			pair.vec.calls = indexingCalls{}
			require.NoError(t, pair.fused.Sync(t.Context(), tc.input.docs))
			slices.Sort(pair.lex.converted)
			slices.Sort(pair.vec.calls.documents)
			slices.Sort(pair.vec.calls.embedded)
			assert.Equal(t, tc.expected.converted, pair.vec.calls.documents)
			got := expected{pair.bleve.IndexingStats(), pair.flat.IndexingStats(),
				pair.lex.converted, pair.vec.calls.embedded, matches(t, pair.flat, "query")}
			assert.Equal(t, tc.expected, got)
			control, err := NewBleveIndex(&testBleveAdapter{})
			require.NoError(t, err)
			require.NoError(t, control.Swap(t.Context(), tc.input.docs))
			assert.Equal(t, matches(t, control, "visit"), matches(t, pair.bleve, "visit"))
			require.NoError(t, control.Close())
			if cfg.Path == "" {
				continue
			}
			want := matches(t, pair.fused, "visit")
			pair.close(t)
			pair = openPair(t, cfg)
			checkLoad(t, pair.fused, true)
			assert.Equal(t, want, matches(t, pair.fused, "visit"))
			assert.Equal(t, tc.expected.matches, matches(t, pair.flat, "query"))
			assert.Nil(t, pair.lex.converted)
			assert.Equal(t, indexingCalls{}, pair.vec.calls)
		}
		for _, index := range []SyncIndex[string]{pair.bleve, pair.flat, pair.fused} {
			assert.ErrorIs(t, index.Sync(t.Context(), nil), errNilCatalog)
		}
	}
}

func TestPersistentSingleChanges(t *testing.T) {
	cfg := cacheConfig(t)
	p := openPair(t, cfg)
	ctx := t.Context()
	require.NoError(t, p.fused.Swap(ctx, map[string]string{"a": "rent", "b": "visit"}))
	before := readCacheFile(t, cfg)
	require.NoError(t, p.fused.Add(ctx, map[string]string{"c": "visit:now"}))
	first := readCacheFile(t, cfg)
	// The previous frame remains in place. Only the head checksum changes.
	start := len(journalHeader) + sha256.Size
	require.Greater(t, len(first), len(before))
	assert.Equal(t, before[start:], first[start:len(before)])
	require.NoError(t, p.fused.Add(ctx, map[string]string{"a": "extra"}))
	require.NoError(t, p.fused.Remove("b"))
	require.NoError(t, p.fused.Remove("b"))
	want := matches(t, p.fused, "visit")
	p.close(t)
	p = openPair(t, cfg)
	checkLoad(t, p.fused, true)
	assert.Equal(t, want, matches(t, p.fused, "visit"))
	assert.Equal(t, []SearchResult{
		{Id: "c", Score: 1, Snippet: "now",
			SnippetLocation: &SnippetLocation{Start: 6}},
		{Id: "a", Score: 0.5, Snippet: "extra"},
	}, matches(t, p.flat, "query"))
	previous := readCacheFile(t, cfg)
	require.NoError(t, p.fused.Sync(ctx, map[string]string{"c": "visit:now", "a": "extra"}))
	assert.Equal(t, previous, readCacheFile(t, cfg))
	assert.Nil(t, p.lex.converted)
	assert.Equal(t, indexingCalls{}, p.vec.calls)
	assert.Equal(t, cacheStats(2, 2, 0, 2, 0), p.flat.IndexingStats())
	assert.Equal(t, IndexingStats{TotalDocuments: 2, ReusedDocuments: 2}, p.bleve.IndexingStats())
	require.NoError(t, p.fused.Sync(ctx, map[string]string{"b": "visit"}))
	assert.Equal(t, cacheStats(1, 0, 2, 1, 0), p.flat.IndexingStats())
	assert.Equal(t, []SearchResult{{Id: "b", Score: 1, Snippet: "visit"}}, matches(t, p.flat, "query"))
}

func TestPersistentPartialWrite(t *testing.T) {
	cfg := cacheConfig(t)
	p := openPair(t, cfg)
	ctx := t.Context()
	docs := map[string]string{"a": "visit"}
	require.NoError(t, p.fused.Sync(ctx, docs))
	// Fail the vector write after the lexical transaction committed. Keep the old
	// cache bytes to model a restart between the two commits for the same ID.
	path := filepath.Join(cfg.Path, cacheFileName)
	require.NoError(t, os.Rename(path, path+".old"))
	require.NoError(t, os.Mkdir(path, 0700))
	docs["a"] = "rent"
	err := p.fused.Sync(ctx, docs)
	var failure *os.LinkError
	require.ErrorAs(t, err, &failure)
	assert.Equal(t, path, failure.New)
	assert.Equal(t, []SearchResult{{Id: "a", Snippet: "visit", Score: 1}}, matches(t, p.flat, "query"))
	assert.Empty(t, matches(t, p.bleve, "visit"))
	p.close(t)
	require.NoError(t, os.Remove(path))
	require.NoError(t, os.Rename(path+".old", path))
	p = openPair(t, cfg)
	checkLoad(t, p.fused, false)
	require.NoError(t, p.fused.Add(ctx, map[string]string{"b": "extra", "c": "extra"}))
	require.NoError(t, p.fused.Remove("c", "missing"))
	p.close(t)
	p = openPair(t, cfg)
	checkLoad(t, p.fused, false)
	docs["b"] = "extra"
	require.NoError(t, p.fused.Sync(ctx, docs))
	assert.Nil(t, p.lex.converted)
	assert.Equal(t, indexingCalls{[]string{"rent"}, []string{"rent"}, []string{"rent"}}, p.vec.calls)
	p.close(t)
	p = openPair(t, cfg)
	checkLoad(t, p.fused, true)
	assert.Equal(t, []SearchResult{{Id: "b", Score: 0.5, Snippet: "extra"},
		{Id: "a", Score: 0.25, Snippet: "rent"}}, matches(t, p.flat, "query"))
}

func TestSyncFailedPreparation(t *testing.T) {
	p := openPair(t, cacheConfig(t))
	docs := map[string]string{"a": "rent"}
	ctx := t.Context()
	require.NoError(t, p.fused.Sync(ctx, docs))
	before := matches(t, p.fused, "rent")
	failure := errors.New("conversion failed")
	p.lex.fail = failure
	docs["a"] = "visit"
	assert.ErrorIs(t, p.fused.Sync(ctx, docs), failure)
	p.lex.fail = nil
	p.vec.batchError = failure
	assert.ErrorIs(t, p.fused.Sync(ctx, docs), failure)
	assert.Equal(t, before, matches(t, p.fused, "rent"))
	p.vec.batchError = nil
	require.NoError(t, p.fused.Sync(ctx, docs))
	assert.Equal(t, []SearchResult{{Id: "a", Score: 1, Snippet: "visit"}}, matches(t, p.flat, "query"))
}
