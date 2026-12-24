package search

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A worker can die after either commit without running Close. Use a real process so
// this also exercises release of the writer lock and native recovery without a checksum.
func TestCatalogWorkerExit(t *testing.T) {
	const stopped = 23
	if len(os.Args) == 5 && os.Args[3] == "catalog-worker" {
		cfg := FlatIndexCacheConfig{
			Path: ".", ChunkingVersion: "passages-1", EmbeddingVersion: "test-1",
		}
		p := openPair(t, cfg)
		ctx := t.Context()
		require.NoError(t, p.fused.Sync(ctx, map[string]string{
			"a": "rent", "b": "extra", "c": "visit",
		}))
		require.NoError(t, p.fused.Remove("b", "c"))
		edits := map[string]string{"a": "visit", "d": "rent"}
		if os.Args[4] == "yes" {
			require.NoError(t, p.bleve.Add(ctx, edits))
		} else {
			require.NoError(t, p.fused.Add(ctx, edits))
		}
		os.Exit(stopped)
	}

	type input struct{ partial string }
	type expected struct {
		ready bool
		flat  []SearchResult
		work  indexingCalls
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	updated := []SearchResult{
		{Id: "a", Score: 1, Snippet: "visit"}, {Id: "d", Score: 0.25, Snippet: "rent"},
	}
	prior := []SearchResult{{Id: "a", Score: 0.25, Snippet: "rent"}}
	work := indexingCalls{[]string{"rent", "visit"}, []string{"rent", "visit"}, []string{"visit"}}
	tests := []testCase{
		{"after both commits", input{"no"}, expected{true, updated, indexingCalls{}}},
		{"after first commit", input{"yes"}, expected{false, prior, work}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := cacheConfig(t)
			require.NoError(t, os.Mkdir(cfg.Path, 0700))
			executable, err := os.Executable()
			require.NoError(t, err)
			cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestCatalogWorkerExit$",
				"--", "catalog-worker", tc.input.partial)
			cmd.Dir = cfg.Path
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			require.ErrorAs(t, err, &exit, "%s", out)
			require.Equal(t, stopped, exit.ExitCode(), "%s", out)

			p := openPair(t, cfg)
			checkLoad(t, p.fused, tc.expected.ready)
			assert.Equal(t, tc.expected.flat, matches(t, p.flat, "query"))
			assert.Equal(t, indexingCalls{}, p.vec.calls)
			require.NoError(t, p.fused.Sync(t.Context(), map[string]string{"a": "visit", "d": "rent"}))
			slices.Sort(p.vec.calls.documents)
			slices.Sort(p.vec.calls.tokens)
			assert.Nil(t, p.lex.converted)
			assert.Equal(t, tc.expected.work, p.vec.calls)
			assert.Equal(t, updated, matches(t, p.flat, "query"))
			want := matches(t, p.fused, "visit")
			p.close(t)
			p = openPair(t, cfg)
			checkLoad(t, p.fused, true)
			assert.Equal(t, want, matches(t, p.fused, "visit"))
		})
	}
}

// Check every boundary in a real multi-frame file, including complete frames
// followed by a missing update. No partial load may replace the current results.
func TestFlatJournalDamageAtEveryByte(t *testing.T) {
	cfg := cacheConfig(t)
	probe := newCacheProbe()
	f := NewFlatIndex(probe, probe, WithPersistentCache(openTestCache(t, cfg)))
	ctx := t.Context()
	require.NoError(t, f.Sync(ctx, map[string]string{"a": "rent", "b": "visit"}))
	old := readCacheFile(t, cfg)
	require.NoError(t, f.Add(ctx, map[string]string{"c": "rent|extra", "d": "extra"}))
	require.NoError(t, f.Remove("a", "d"))
	data := readCacheFile(t, cfg)
	path := filepath.Join(cfg.Path, cacheFileName)
	check := func(damaged []byte, action string, pos int) {
		t.Helper()
		require.NoError(t, os.WriteFile(path, damaged, 0600))
		loaded, err := f.Load(ctx)
		require.ErrorIs(t, err, errCacheDamaged, "%s at %d", action, pos)
		require.False(t, loaded)
	}
	want := matches(t, f, "query")
	stats := f.IndexingStats()
	probe.calls = indexingCalls{}
	for i := range data {
		check(data[:i], "truncate", i)
		data[i] ^= 1
		check(data, "bit change", i)
		data[i] ^= 1
	}
	// A crash can leave a complete new record with the previous head still on disk.
	mixed := bytes.Clone(data)
	copy(mixed, old)
	check(mixed, "old head", len(old))
	assert.Equal(t, want, matches(t, f, "query"))
	assert.Equal(t, stats, f.IndexingStats())
	assert.Equal(t, indexingCalls{}, probe.calls)
	require.NoError(t, f.Sync(ctx, map[string]string{"b": "visit", "c": "rent|extra"}))
	checkLoad(t, f, true)
	assert.Equal(t, want, matches(t, f, "query"))
	assert.Equal(t, indexingCalls{}, probe.calls)
}

// Even a full replacement cannot fit. Verify the last publication and file
// independently, then admit a smaller edit and reuse the same cache again.
func TestFlatJournalSpaceFailure(t *testing.T) {
	cfg := cacheConfig(t)
	p := newCacheProbe()
	ctx := t.Context()
	cache := openTestCache(t, cfg)
	initial := NewFlatIndex(p, p, WithPersistentCache(cache))
	require.NoError(t, initial.Add(ctx, map[string]string{"a": "visit"}))
	before := readCacheFile(t, cfg)
	require.NoError(t, cache.Close())
	cfg.MaxBytes = len(before)
	cache = openTestCache(t, cfg)
	f := NewFlatIndex(p, p, WithPersistentCache(cache))
	checkLoad(t, f, true)
	want := matches(t, f, "query")
	stats := f.IndexingStats()
	checkRejected := func(err error) {
		t.Helper()
		require.ErrorIs(t, err, errCacheSize)
		require.Equal(t, before, readCacheFile(t, cfg))
		assert.Equal(t, want, matches(t, f, "query"))
		assert.Equal(t, stats, f.IndexingStats())
		checkLoad(t, f, true)
	}
	checkRejected(f.Add(ctx, map[string]string{"a": "visit|extra"}))
	checkRejected(f.Add(ctx, map[string]string{"a": "rent", "b": "extra"}))
	checkRejected(f.Sync(ctx, map[string]string{"a": "visit|extra"}))
	require.NoError(t, f.Add(ctx, map[string]string{"a": "rent"}))
	require.NoError(t, cache.Close())
	f = NewFlatIndex(p, p, WithPersistentCache(openTestCache(t, cfg)))
	checkLoad(t, f, true)
	assert.Equal(t, []SearchResult{{Id: "a", Score: 0.25, Snippet: "rent"}}, matches(t, f, "query"))
}

// A cache can disappear during deployment. Reuse the other source, but do
// not serve the pair until a complete catalog has restored the missing one.
func TestMissingSearchSource(t *testing.T) {
	type input struct{ missing string }
	type expected struct {
		ready     bool
		lex, flat IndexingStats
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	warm := IndexingStats{TotalDocuments: 1, ReusedDocuments: 1}
	cold := IndexingStats{TotalDocuments: 1, ProcessedDocuments: 1}
	tests := []testCase{
		{"missing lexical", input{"gent-bleve"}, expected{false, cold, cacheStats(1, 1, 0, 1, 0)}},
		{"missing semantic", input{cacheFileName}, expected{false, warm, cacheStats(1, 0, 0, 1, 1)}},
		{"both present", input{}, expected{true, warm, cacheStats(1, 1, 0, 1, 0)}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := cacheConfig(t)
			ctx := t.Context()
			docs := map[string]string{"a": "rent"}
			p := openPair(t, cfg)
			require.NoError(t, p.fused.Sync(ctx, docs))
			want := matches(t, p.fused, "rent")
			p.close(t)
			if tc.input.missing != "" {
				path := filepath.Join(cfg.Path, tc.input.missing)
				require.NoError(t, os.Rename(path, path+".old"))
			}
			p = openPair(t, cfg)
			checkLoad(t, p.fused, tc.expected.ready)
			require.NoError(t, p.fused.Sync(ctx, docs))
			assert.Equal(t, tc.expected.lex, p.bleve.IndexingStats())
			assert.Equal(t, tc.expected.flat, p.flat.IndexingStats())
			assert.Equal(t, want, matches(t, p.fused, "rent"))
			checkLoad(t, p.fused, true)
			assert.Equal(t, warm, p.bleve.IndexingStats())
			assert.Equal(t, cacheStats(1, 1, 0, 1, 0), p.flat.IndexingStats())
			p.close(t)
			p = openPair(t, cfg)
			checkLoad(t, p.fused, true)
			assert.Equal(t, want, matches(t, p.fused, "rent"))
		})
	}
}
