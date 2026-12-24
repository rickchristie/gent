package search

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/blevesearch/bleve/v2/index/scorch"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func openLexical(t *testing.T, dir string) *BleveIndex[string] {
	t.Helper()
	var opts []BleveOption
	if dir != "" {
		opts = append(opts, WithBlevePersistentCache(BleveCacheConfig{dir, "test"}))
	}
	idx, err := NewBleveIndex[string](&lexicalProbe{}, opts...)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, idx.Close()) })
	return idx
}

func TestScorchIndex(t *testing.T) {
	ctx := t.Context()
	checkEngine := func(idx *BleveIndex[string]) {
		t.Helper()
		engine, err := idx.index.Advanced()
		require.NoError(t, err)
		assert.IsType(t, (*scorch.Scorch)(nil), engine)
	}
	dir := t.TempDir()
	words := openLexical(t, "")
	disk := openLexical(t, dir)
	checkEngine(words)
	checkEngine(disk)
	docs := map[string]string{"a": "pay rent", "b": "rent receipt"}
	require.NoError(t, words.Sync(ctx, docs))
	require.NoError(t, disk.Sync(ctx, docs))
	checkEngine(disk)
	want := matches(t, words, "rent")
	require.Len(t, want, 2)
	assert.Equal(t, want, matches(t, disk, "rent"))
	require.NoError(t, disk.Close())
	disk = openLexical(t, dir)
	checkLoad(t, disk, true)
	checkEngine(disk)
	assert.Equal(t, want, matches(t, disk, "rent"))
}

// The storage label is insufficient to identify the engine. Never let Bleve open a
// different engine. Keep the compatible vector catalog for a complete reconciliation.
func TestOtherLexicalEngine(t *testing.T) {
	ctx := t.Context()
	cfg := cacheConfig(t)
	f := openPair(t, cfg)
	docs := map[string]string{"a": "rent"}
	require.NoError(t, f.fused.Sync(ctx, docs))
	want := matches(t, f.fused, "rent")
	f.close(t)

	path := filepath.Join(cfg.Path, "gent-bleve", "index_meta.json")
	metadata := []byte(`{"storage":"scorch","index_type":"other"}`)
	require.NoError(t, os.WriteFile(path, metadata, 0600))
	f = openPair(t, cfg)
	checkLoad(t, f.fused, false)
	assert.ErrorIs(t, f.bleve.Add(ctx, map[string]string{"b": "visit"}), errRequireSync)
	assert.ErrorIs(t, f.bleve.Remove("a"), errRequireSync)
	unchanged, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, metadata, unchanged)
	require.NoError(t, f.fused.Sync(ctx, docs))
	assert.Equal(t, IndexingStats{TotalDocuments: 1, ProcessedDocuments: 1}, f.bleve.IndexingStats())
	assert.Equal(t, cacheStats(1, 1, 0, 1, 0), f.flat.IndexingStats())
	assert.Equal(t, indexingCalls{}, f.vec.calls)
	assert.Equal(t, want, matches(t, f.fused, "rent"))
	f.close(t)
	f = openPair(t, cfg)
	checkLoad(t, f.fused, true)
	assert.Equal(t, want, matches(t, f.fused, "rent"))
}

func TestScorchSegmentDamage(t *testing.T) {
	type input struct {
		remove, unclean bool
	}
	type expected struct {
		failure  error
		restored bool
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	repair := expected{errBleveDamage, true}
	for _, tc := range []testCase{
		{"changed segment", input{}, repair},
		{"lost segment", input{remove: true}, repair},
		{"lost segment after worker exit", input{remove: true, unclean: true}, repair},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, dir := t.Context(), t.TempDir()
			idx := openLexical(t, dir)
			require.NoError(t, idx.Add(ctx, map[string]string{"a": "old"}))
			require.NoError(t, idx.Add(ctx, map[string]string{"a": "new"}))
			want := matches(t, idx, "new")
			require.Len(t, want, 1)
			require.NoError(t, idx.Close())
			catalog := filepath.Join(dir, "gent-bleve")
			if tc.input.unclean {
				// Without a checksum Scorch can select an older snapshot after file loss.
				require.NoError(t, os.Remove(filepath.Join(catalog, "checksum")))
			}
			segments, err := filepath.Glob(filepath.Join(catalog, "store", "*.zap"))
			require.NoError(t, err)
			require.NotEmpty(t, segments)
			latest := segments[len(segments)-1]
			if tc.input.remove {
				require.NoError(t, os.Remove(latest))
			} else {
				data, err := os.ReadFile(latest)
				require.NoError(t, err)
				data[len(data)/2] ^= 1
				require.NoError(t, os.WriteFile(latest, data, 0600))
			}
			idx = openLexical(t, dir)
			loaded, err := idx.Load(ctx)
			assert.False(t, loaded)
			assert.ErrorIs(t, err, tc.expected.failure)
			assert.Equal(t, []SearchResult{}, matches(t, idx, "old"))
			require.NoError(t, idx.Sync(ctx, map[string]string{"a": "new"}))
			assert.ErrorIs(t, idx.IndexingStats().CacheError, tc.expected.failure)
			assert.Equal(t, want, matches(t, idx, "new"))
			require.NoError(t, idx.Close())
			idx = openLexical(t, dir)
			checkLoad(t, idx, tc.expected.restored)
			assert.Equal(t, want, matches(t, idx, "new"))
		})
	}
}

// Scorch removes orphan segment files when it opens the index. A rebuild must stop
// before giving it a directory that contains files outside the native layout.
func TestScorchProtectsUnrelatedFiles(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	idx := openLexical(t, dir)
	require.NoError(t, idx.Add(ctx, map[string]string{"a": "original"}))
	want := matches(t, idx, "original")
	require.NoError(t, idx.Close())

	path := filepath.Join(dir, "gent-bleve", "store", "unrelated.zap")
	data := []byte("keep this file")
	require.NoError(t, os.WriteFile(path, data, 0600))
	idx = openLexical(t, dir)
	loaded, err := idx.Load(ctx)
	assert.False(t, loaded)
	assert.ErrorIs(t, err, errBleveDamage)
	assert.ErrorIs(t, idx.Sync(ctx, map[string]string{"b": "change"}), errBleveDamage)
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, data, got)
	require.NoError(t, os.Remove(path))
	checkLoad(t, idx, true)
	assert.Equal(t, want, matches(t, idx, "original"))
}

func TestScorchWriteFailure(t *testing.T) {
	type input struct{ restoreFiles bool }
	type expected struct{ stats IndexingStats }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, tc := range []testCase{
		{"reopen", input{true}, expected{IndexingStats{TotalDocuments: 1, ReusedDocuments: 1}}},
		{"rebuild", input{}, expected{IndexingStats{TotalDocuments: 1, ProcessedDocuments: 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, dir := t.Context(), t.TempDir()
			idx := openLexical(t, dir)
			docs := map[string]string{"a": "original"}
			require.NoError(t, idx.Sync(ctx, docs))
			stats := idx.IndexingStats()
			want := matches(t, idx, "original")

			// Block the new segment file after Scorch has opened the metadata database.
			store := filepath.Join(dir, "gent-bleve", "store")
			require.NoError(t, os.Rename(store, store+".offline"))
			require.NoError(t, os.WriteFile(store, []byte("blocked"), 0600))
			require.Error(t, idx.Add(ctx, map[string]string{
				"a": "unpublished", "b": "unpublished",
			}))
			got, err := idx.Search(ctx, "unpublished", 1)
			assert.Nil(t, got)
			assert.ErrorIs(t, err, errRequireSync)
			assert.Equal(t, stats, idx.IndexingStats())
			loaded, err := idx.Load(ctx)
			assert.False(t, loaded)
			assert.ErrorIs(t, err, errBleveDamage)
			require.NoError(t, os.Remove(store))
			if tc.input.restoreFiles {
				require.NoError(t, os.Rename(store+".offline", store))
			}
			// Repeating the original input must not skip the repair on a stale fingerprint.
			require.NoError(t, idx.Sync(ctx, docs))
			gotStats := idx.IndexingStats()
			if !tc.input.restoreFiles {
				assert.ErrorIs(t, gotStats.CacheError, errBleveDamage)
				gotStats.CacheError = nil
			}
			assert.Equal(t, tc.expected.stats, gotStats)
			assert.Equal(t, want, matches(t, idx, "original"))
			assert.Equal(t, []SearchResult{}, matches(t, idx, "unpublished"))
			require.NoError(t, idx.Close())
			idx = openLexical(t, dir)
			checkLoad(t, idx, true)
			assert.Equal(t, want, matches(t, idx, "original"))
		})
	}
}
