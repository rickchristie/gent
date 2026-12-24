package search

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBlevePersistentIdentity(t *testing.T) {
	type input struct {
		version, analyzer string
		snippets          bool
	}
	type expected struct {
		ready       bool
		conversions []string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	rebuild := expected{false, []string{"rent"}}
	tests := []testCase{
		{"same", input{"one", "standard", true}, expected{true, nil}},
		{"display only", input{"one", "standard", false}, expected{true, nil}},
		{"conversion", input{"two", "standard", true}, rebuild},
		{"analyzer", input{"one", "keyword", true}, rebuild},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			ctx := t.Context()
			cfg := BleveCacheConfig{dir, "one"}
			docs := map[string]string{"a": "rent"}
			initial, err := NewBleveIndex[string](&lexicalProbe{}, WithBlevePersistentCache(cfg))
			require.NoError(t, err)
			checkLoad(t, initial, false)
			require.NoError(t, initial.Sync(ctx, docs))
			other, err := NewBleveIndex[string](&lexicalProbe{}, WithBlevePersistentCache(cfg))
			assert.Nil(t, other)
			assert.EqualError(t, err, "search: Bleve cache \""+dir+"\" already has a writer")
			require.NoError(t, initial.Close())
			cfg.IndexVersion = tc.input.version
			adapter := &lexicalProbe{analyzer: tc.input.analyzer}
			idx, err := NewBleveIndex[string](adapter, WithBlevePersistentCache(cfg),
				WithBleveSnippetText(tc.input.snippets), WithKneeTruncation(false))
			require.NoError(t, err)
			checkLoad(t, idx, tc.expected.ready)
			if !tc.expected.ready {
				assert.ErrorIs(t, idx.Add(ctx, map[string]string{"b": "visit"}), errRequireSync)
			}
			require.NoError(t, idx.Sync(ctx, docs))
			assert.Equal(t, tc.expected.conversions, adapter.converted)
			require.Len(t, matches(t, idx, "rent"), 1)
			require.NoError(t, idx.Close())
			require.NoError(t, filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if path == dir {
					return nil
				}
				info, err := entry.Info()
				if err != nil {
					return err
				}
				want := os.FileMode(0600)
				if entry.IsDir() {
					want = 0700
				}
				assert.Equal(t, want, info.Mode().Perm(), path)
				return nil
			}))
		})
	}
}

func TestLoadFlatSettings(t *testing.T) {
	type input struct {
		model, chunker      string
		maxBytes, maxChunks int
		snippet             bool
	}
	type expected struct {
		ready  bool
		err    error
		chunks int
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	tests := []testCase{
		{"same", input{"test-1", "passages-1", 0, 2, true}, expected{true, nil, 2}},
		{"model or tokenizer", input{"other", "passages-1", 0, 2, true}, expected{}},
		{"splitter", input{"test-1", "other", 0, 2, true}, expected{}},
		{"location only", input{"test-1", "passages-1", 0, 2, false}, expected{}},
		{"size", input{"test-1", "passages-1", 1, 2, true}, expected{false, errCacheSize, 0}},
		{"chunk count", input{"test-1", "passages-1", 0, 1, true},
			expected{false, ErrChunkLimitExceeded, 0}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := cacheConfig(t)
			fixture := openPair(t, cfg)
			docs := map[string]string{"a": "visit|rent"}
			require.NoError(t, fixture.fused.Sync(t.Context(), docs))
			fixture.close(t)
			cfg.EmbeddingVersion, cfg.ChunkingVersion = tc.input.model, tc.input.chunker
			cfg.MaxBytes = tc.input.maxBytes
			p := newCacheProbe()
			idx := NewFlatIndex(p, p, WithPersistentCache(openTestCache(t, cfg)),
				WithMaxChunks(tc.input.maxChunks), WithFlatSnippetText(tc.input.snippet))
			ok, err := idx.Load(t.Context())
			assert.ErrorIs(t, err, tc.expected.err)
			assert.Equal(t, tc.expected.ready, ok)
			assert.Equal(t, tc.expected.chunks, idx.ChunkCount())
			assert.Equal(t, indexingCalls{}, p.calls)
			if cfg.MaxBytes == 1 {
				assert.ErrorIs(t, idx.Sync(t.Context(), docs), errCacheSize)
				assert.Equal(t, 0, idx.ChunkCount())
				return
			}
			require.NoError(t, idx.Sync(t.Context(), map[string]string{}))
			checkLoad(t, idx, true)
			assert.Equal(t, 0, idx.ChunkCount())
		})
	}
}

func TestDamagedCatalogRepair(t *testing.T) {
	type input struct {
		lexical bool
		cut     int
	}
	type expected struct {
		failure            error
		reuseLex, reuseVec int
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	damaged := expected{errCacheDamaged, 2, 0}
	tests := []testCase{
		{"changed native bytes", input{lexical: true}, expected{errBleveDamage, 0, 2}},
		{"changed vector", input{}, damaged},
		{"partial frame", input{cut: 1}, damaged},
		{"missing whole frame", input{cut: math.MaxInt}, damaged},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := cacheConfig(t)
			f := openPair(t, cfg)
			docs := map[string]string{"a": "rent"}
			ctx := t.Context()
			require.NoError(t, f.fused.Sync(ctx, docs))
			base := readCacheFile(t, cfg)
			docs["b"] = "visit"
			require.NoError(t, f.fused.Add(ctx, map[string]string{"b": "visit"}))
			want := matches(t, f.fused, "visit")
			f.close(t)
			path := filepath.Join(cfg.Path, cacheFileName)
			if tc.input.lexical {
				path = filepath.Join(cfg.Path, "gent-bleve", "store", "root.bolt")
			}
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			if tc.input.cut != 0 {
				data = data[:max(len(base), len(data)-tc.input.cut)]
			} else {
				data[len(data)/2] ^= 1
			}
			require.NoError(t, os.WriteFile(path, data, 0600))
			f = openPair(t, cfg)
			loaded, err := f.fused.Load(ctx)
			assert.False(t, loaded)
			assert.ErrorIs(t, err, tc.expected.failure)
			require.NoError(t, f.fused.Sync(ctx, docs))
			assert.Equal(t, tc.expected.reuseLex, f.bleve.IndexingStats().ReusedDocuments)
			assert.Equal(t, tc.expected.reuseVec, f.flat.IndexingStats().ReusedDocuments)
			assert.Equal(t, want, matches(t, f.fused, "visit"))
			f.close(t)
			f = openPair(t, cfg)
			checkLoad(t, f.fused, true)
			assert.Equal(t, want, matches(t, f.fused, "visit"))
		})
	}
}

func TestJournalCompaction(t *testing.T) {
	cfg := cacheConfig(t)
	cfg.MaxBytes = 1000
	cache := openTestCache(t, cfg)
	p := newCacheProbe()
	index := NewFlatIndex(p, p, WithPersistentCache(cache))
	ctx := t.Context()
	require.NoError(t, index.Add(ctx, map[string]string{"a": "rent"}))
	for i := range 20 {
		text := "rent"
		if i%2 == 1 {
			text = "visit"
		}
		require.NoError(t, index.Add(ctx, map[string]string{"b": text}))
		require.NoError(t, index.Remove("a"))
		require.NoError(t, index.Add(ctx, map[string]string{"a": "rent"}))
		assert.LessOrEqual(t, len(readCacheFile(t, cfg)), cfg.MaxBytes)
		checkLoad(t, index, true)
	}
	want := []SearchResult{{Id: "b", Snippet: "visit", Score: 1},
		{Id: "a", Snippet: "rent", Score: 0.25}}
	assert.Equal(t, want, matches(t, index, "query"))
}

func TestSyncCancellationAndBudget(t *testing.T) {
	p := openPair(t, cacheConfig(t))
	docs := map[string]string{"a": "rent"}
	ctx := t.Context()
	require.NoError(t, p.fused.Sync(ctx, docs))
	before := matches(t, p.fused, "rent")
	stopped, cancel := context.WithCancel(ctx)
	p.lex.cancel = cancel
	defer cancel()
	docs["a"] = "visit"
	assert.ErrorIs(t, p.bleve.Swap(stopped, docs), context.Canceled)
	for _, index := range []LoadableIndex{p.bleve, p.flat, p.fused} {
		loaded, err := index.Load(stopped)
		assert.False(t, loaded)
		assert.ErrorIs(t, err, context.Canceled)
	}
	assert.Equal(t, before, matches(t, p.fused, "rent"))
	p.lex.cancel = nil
	stopped, cancel = context.WithCancel(ctx)
	defer cancel()
	p.vec.onBatch = cancel
	assert.ErrorIs(t, p.fused.Sync(stopped, docs), context.Canceled)
	assert.Equal(t, before, matches(t, p.fused, "rent"))
	p.vec.onBatch = nil
	p.vec.calls = indexingCalls{}
	limited := NewFlatIndex(p.vec, p.vec, WithMaxChunks(0))
	pair := NewFusedIndex(&WeightedLinearFuser{}, map[string]SearchIndex[string]{
		"a": p.flat, "b": limited, "c": p.bleve,
	}, nil)
	assert.ErrorIs(t, pair.Sync(ctx, docs), ErrChunkLimitExceeded)
	assert.ErrorIs(t, pair.Add(ctx, map[string]string{"a": "visit"}), ErrChunkLimitExceeded)
	assert.Nil(t, p.vec.calls.embedded)
	assert.Equal(t, before, matches(t, p.fused, "rent"))
}

// A pre-journal file can omit single-document updates. Only a full catalog can replace it.
func TestRejectPreJournalCatalog(t *testing.T) {
	cfg := cacheConfig(t)
	cache := openTestCache(t, cfg)
	data, err := os.ReadFile("testdata/flat-v0.21.0.bin")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(cfg.Path, cacheFileName), data, 0600))
	adapter := newCacheProbe()
	flat := NewFlatIndex(adapter, adapter, WithPersistentCache(cache))
	loaded, err := flat.Load(t.Context())
	require.ErrorIs(t, err, errCacheDamaged)
	assert.False(t, loaded)
	assert.Equal(t, indexingCalls{}, adapter.calls)
	require.NoError(t, flat.Sync(t.Context(), map[string]string{"a": "rent", "b": "visit"}))
	want := []SearchResult{{Id: "b", Score: 1, Snippet: "visit"},
		{Id: "a", Score: 0.25, Snippet: "rent"}}
	cold := cacheStats(2, 0, 0, 2, 2)
	cold.CacheError = errCacheDamaged
	assert.Equal(t, cold, flat.IndexingStats())
	assert.Equal(t, want, matches(t, flat, "query"))
	require.NoError(t, cache.Close())
	adapter = newCacheProbe()
	flat = NewFlatIndex(adapter, adapter, WithPersistentCache(openTestCache(t, cfg)))
	checkLoad(t, flat, true)
	assert.Equal(t, want, matches(t, flat, "query"))
	assert.Equal(t, indexingCalls{}, adapter.calls)
}
