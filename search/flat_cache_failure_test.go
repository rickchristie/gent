package search

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"math"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func readCacheFile(t *testing.T, config FlatIndexCacheConfig) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(config.Path, cacheFileName))
	require.NoError(t, err)
	return data
}

func TestFlatCacheRestart(t *testing.T) {
	type input struct {
		damage func([]byte) []byte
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
	docs := map[string]string{"policy": "rent"}
	text := []string{"rent"}
	cold := cacheStats(1, 0, 0, 1, 1)
	cold.CacheError = errCacheDamaged
	rebuilt := expected{cold, indexingCalls{text, text, text}}
	tests := []testCase{
		{"interrupted write", input{}, expected{stats: cacheStats(1, 1, 0, 1, 0)}},
		{"partial file", input{func(b []byte) []byte { return b[:1] }}, rebuilt},
		{"corrupt vector", input{func(b []byte) []byte {
			b[len(b)/2] ^= 1
			return b
		}}, rebuilt},
		{"future format", input{func(b []byte) []byte {
			b[len(cacheHeader)-1]++
			return checksumCache(b[:len(b)-sha256.Size])
		}}, rebuilt},
		{"missing record", input{func(b []byte) []byte {
			return checksumCache(b[:len(b)-sha256.Size-1])
		}}, rebuilt},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			config := cacheConfig(t)
			cache := openTestCache(t, config)
			p := newCacheProbe()
			ctx := t.Context()
			require.NoError(t, NewFlatIndex(p, p, WithPersistentCache(cache)).Swap(ctx, docs))
			require.NoError(t, cache.Close())
			path := filepath.Join(config.Path, cacheFileName)
			require.NoError(t, os.WriteFile(path+".tmp", []byte("unfinished"), 0600))
			if tc.input.damage != nil {
				data := tc.input.damage(readCacheFile(t, config))
				require.NoError(t, os.WriteFile(path, data, 0600))
			}

			cache = openTestCache(t, config)
			p = newCacheProbe()
			index := NewFlatIndex(p, p, WithPersistentCache(cache))
			require.NoError(t, index.Swap(ctx, docs))
			stats := index.IndexingStats()
			if tc.expected.stats.CacheError != nil {
				require.ErrorIs(t, stats.CacheError, tc.expected.stats.CacheError)
				assert.EqualError(t, stats.CacheError, tc.expected.stats.CacheError.Error())
				stats.CacheError = tc.expected.stats.CacheError
			}
			assert.Equal(t, tc.expected, expected{stats, p.calls})
			got, err := index.Search(ctx, "query", 1)
			require.NoError(t, err)
			assert.Equal(t, []SearchResult{{Id: "policy", Snippet: "rent", Score: 0.25}}, got)
			require.NoError(t, index.Swap(ctx, map[string]string{"policy": "visit"}))
			require.NoError(t, index.IndexingStats().CacheError)
			require.NoError(t, cache.Close())
			entries, err := os.ReadDir(config.Path)
			require.NoError(t, err)
			require.Len(t, entries, 1)
			assert.Equal(t, cacheFileName, entries[0].Name())
			info, err := entries[0].Info()
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0600), info.Mode().Perm())
		})
	}
}

func checksumCache(data []byte) []byte {
	digest := sha256.Sum256(data)
	return append(data, digest[:]...)
}

func TestFlatCacheWriteFailure(t *testing.T) {
	config := cacheConfig(t)
	cache := openTestCache(t, config)
	ctx := t.Context()
	probe := newCacheProbe()
	index := NewFlatIndex(probe, probe, WithPersistentCache(cache))
	require.NoError(t, index.Swap(ctx, map[string]string{"old": "rent"}))
	before := readCacheFile(t, config)

	// A non-empty directory at the temporary path makes a write fail even as root.
	block := filepath.Join(config.Path, cacheFileName+".tmp")
	file := filepath.Join(block, "keep")
	require.NoError(t, os.Mkdir(block, 0700))
	require.NoError(t, os.WriteFile(file, before, 0600))
	docs := map[string]string{"current": "visit"}
	require.NoError(t, index.Swap(ctx, docs))
	var pathErr *os.PathError
	require.ErrorAs(t, index.IndexingStats().CacheError, &pathErr)
	assert.Equal(t, block, pathErr.Path)
	assert.Equal(t, before, readCacheFile(t, config))
	got, err := index.Search(ctx, "query", 1)
	require.NoError(t, err)
	assert.Equal(t, []SearchResult{{Id: "current", Snippet: "visit", Score: 1}}, got)

	require.NoError(t, os.Remove(file))
	require.NoError(t, os.Remove(block))
	probe.calls = indexingCalls{}
	require.NoError(t, index.Swap(ctx, docs))
	assert.Equal(t, indexingCalls{}, probe.calls)
	assert.Equal(t, cacheStats(1, 1, 0, 1, 0), index.IndexingStats())
	require.NoError(t, cache.Close())
	cache = openTestCache(t, config)
	index = NewFlatIndex(probe, probe, WithPersistentCache(cache))
	require.NoError(t, index.Swap(ctx, docs))
	assert.Equal(t, cacheStats(1, 1, 0, 1, 0), index.IndexingStats())
	assert.Equal(t, indexingCalls{}, probe.calls)
}

func TestFlatCacheFailedBuild(t *testing.T) {
	type input struct {
		cancel bool
	}
	type expected struct {
		cause error
		err   string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	failed := errors.New("no vector")
	tests := []testCase{
		{"cancel during inference", input{true}, expected{context.Canceled, "context canceled"}},
		{"model error", input{}, expected{failed, "search: embedding failed for b: no vector"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			config := cacheConfig(t)
			cache := openTestCache(t, config)
			probe := newCacheProbe()
			index := NewFlatIndex(probe, probe, WithPersistentCache(cache))
			docs := map[string]string{"a": "rent"}
			require.NoError(t, index.Swap(t.Context(), docs))
			before := readCacheFile(t, config)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.input.cancel {
				probe.onBatch = cancel
			} else {
				probe.batchError = failed
			}
			err := index.Swap(ctx, map[string]string{"b": "visit"})
			assert.ErrorIs(t, err, tc.expected.cause)
			assert.EqualError(t, err, tc.expected.err)
			assert.Equal(t, before, readCacheFile(t, config))
			assert.Equal(t, cacheStats(1, 0, 0, 1, 1), index.IndexingStats())
			got, err := index.Search(t.Context(), "query", 1)
			require.NoError(t, err)
			assert.Equal(t, []SearchResult{{Id: "a", Score: 0.25, Snippet: "rent"}}, got)
			require.NoError(t, index.Swap(t.Context(), docs))
			assert.Equal(t, cacheStats(1, 1, 0, 1, 0), index.IndexingStats())
		})
	}
}

func TestFlatCacheSize(t *testing.T) {
	config := cacheConfig(t)
	cache := openTestCache(t, config)
	probe := newCacheProbe()
	docs := map[string]string{"a": "rent"}
	ctx := t.Context()
	require.NoError(t, NewFlatIndex(probe, probe, WithPersistentCache(cache)).Swap(ctx, docs))
	require.NoError(t, cache.Close())
	original := readCacheFile(t, config)
	config.MaxBytes = len(original)
	cache = openTestCache(t, config)
	index := NewFlatIndex(probe, probe, WithPersistentCache(cache))
	require.NoError(t, index.Swap(ctx, docs))
	assert.Equal(t, cacheStats(1, 1, 0, 1, 0), index.IndexingStats())
	require.NoError(t, index.Swap(ctx, map[string]string{"a": "rent|extra"}))
	assert.ErrorIs(t, index.IndexingStats().CacheError, errCacheSize)
	assert.Equal(t, 2, index.ChunkCount())
	assert.Equal(t, original, readCacheFile(t, config))
	require.NoError(t, cache.Close())
	config.MaxBytes--
	cache = openTestCache(t, config)
	index = NewFlatIndex(probe, probe, WithPersistentCache(cache))
	require.NoError(t, index.Swap(ctx, nil))
	stats := index.IndexingStats()
	assert.ErrorIs(t, stats.CacheError, errCacheSize)
	assert.EqualError(t, stats.CacheError, errCacheSize.Error())
	assert.Equal(t, 0, index.ChunkCount())
}

func TestFlatCacheGenerations(t *testing.T) {
	cache := openTestCache(t, cacheConfig(t))
	ctx := t.Context()
	p := newCacheProbe()
	old := NewFlatIndex(p, p, WithPersistentCache(cache))
	require.NoError(t, old.Swap(ctx, map[string]string{"a": "visit:old", "b": "rent"}))
	want := []SearchResult{
		{Id: "a", Score: 1, Snippet: "old", SnippetLocation: &SnippetLocation{Start: 6}},
		{Id: "b", Score: 0.25, Snippet: "rent"},
	}
	var wg sync.WaitGroup
	for worker := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			q := newCacheProbe()
			for range 8 {
				index := NewFlatIndex(q, q, WithPersistentCache(cache))
				err := index.Swap(ctx, map[string]string{"a": "rent|visit:new", "b": "rent"})
				if !assert.NoError(t, err) {
					return
				}
				assert.NoError(t, index.IndexingStats().CacheError)
				assert.NoError(t, index.Remove("b"))
				got, err := index.Search(ctx, "query", 1)
				assert.NoError(t, err)
				assert.Equal(t, []SearchResult{{
					Id: "a", Score: 1, Snippet: "new", SnippetLocation: &SnippetLocation{Start: 11},
				}}, got, worker)
				got[0].SnippetLocation.Start = math.MaxInt
				got, err = old.Search(ctx, "query", 2)
				assert.NoError(t, err)
				assert.Equal(t, want, got)
			}
			assert.Empty(t, q.calls.embedded)
		}()
	}
	wg.Wait()
	require.NoError(t, cache.Close())
	got, err := old.Search(ctx, "query", 2)
	require.NoError(t, err)
	assert.Equal(t, want, got)
	require.NoError(t, old.Swap(ctx, map[string]string{"c": "extra"}))
	assert.ErrorIs(t, old.IndexingStats().CacheError, errCacheClosed)
}

func FuzzFlatCacheFile(f *testing.F) {
	var buf bytes.Buffer
	catalog := &cachedCatalog{
		vectors: map[cacheDigest][]float32{{}: {1}},
		documents: map[string]*cachedDocument{
			"a": {chunks: []cachedChunk{{snippet: "present"}}},
		},
	}
	require.NoError(f, writeCatalog(f.Context(), &buf, catalog, 1024))
	f.Add(buf.Bytes()[:buf.Len()-sha256.Size])
	f.Add([]byte(cacheHeader))
	f.Fuzz(func(t *testing.T, body []byte) {
		got, err := decodeCatalog(t.Context(), body, cacheDigest{}, 1)
		if err != nil || got == nil {
			return
		}
		var data bytes.Buffer
		require.NoError(t, writeCatalog(t.Context(), &data, got, len(body)+sha256.Size))
		raw := data.Bytes()
		replay, err := decodeCatalog(t.Context(), raw[:len(raw)-sha256.Size], cacheDigest{}, 1)
		require.NoError(t, err)
		assert.Equal(t, got.documents, replay.documents)
		assert.Equal(t, got.chunking, replay.chunking)
		require.Len(t, replay.vectors, len(got.vectors))
		for key, vector := range got.vectors {
			// Arbitrary inputs include NaNs. Compare the exact float bits.
			require.Len(t, replay.vectors[key], 1)
			assert.Equal(t, math.Float32bits(vector[0]), math.Float32bits(replay.vectors[key][0]))
		}
	})
}
