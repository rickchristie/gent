package search

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBleveWithoutSnippetText(t *testing.T) {
	type input struct {
		vectors bool
		doc     map[string]any
	}
	type expected struct {
		text     string
		location *SnippetLocation
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, tc := range []testCase{
		{"nested field", input{true, map[string]any{
			"tags": [][]string{{"billing"}, {"other", "€ refund guide"}},
		}}, expected{"€ <mark>refund</mark> guide", &SnippetLocation{
			Field: "tags", ArrayPositions: []int{1, 1}, Start: 4,
		}}},
		{"ID fallback", input{false, map[string]any{"body": "refund guide"}},
			expected{"policy", nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			search := func(opts ...BleveOption) []SearchResult {
				t.Helper()
				idx, err := NewBleveIndex(&offsetBleveAdapter{termVectors: tc.input.vectors}, opts...)
				require.NoError(t, err)
				t.Cleanup(func() { assert.NoError(t, idx.Close()) })
				require.NoError(t, idx.Add(t.Context(), "policy", tc.input.doc))
				hits, err := idx.Search(t.Context(), "refund", 1)
				require.NoError(t, err)
				return hits
			}
			want := search()
			require.Len(t, want, 1)
			require.Equal(t, tc.expected, expected{want[0].Snippet, want[0].SnippetLocation})
			want[0].Snippet = ""
			assert.Equal(t, want, search(WithBleveSnippetText(false)))
		})
	}
}

func TestFlatWithoutSnippetText(t *testing.T) {
	type input struct {
		options []FlatOption
	}
	type expected struct {
		results []SearchResult
		err     string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	want := expected{
		results: []SearchResult{
			{Id: "a", Score: 1, SnippetLocation: &SnippetLocation{Start: 0}},
			{Id: "b", Score: 0.5},
		},
		err: `search: document "a" chunk 0 has negative snippet offset -1`,
	}
	for _, tc := range []testCase{
		{"unbounded", input{}, want},
		{"bounded", input{[]FlatOption{WithMaxChunks(3)}}, want},
		{"cached", input{[]FlatOption{WithPersistentCache(openTestCache(t, cacheConfig(t)))}}, want},
	} {
		t.Run(tc.name, func(t *testing.T) {
			adapter := &fixedChunkAdapter{chunksByDoc: map[string][]Chunk{
				"policy": {
					{Text: "rent", Snippet: "Old title", SnippetOffset: intPtr(8)},
					{Text: "visit", SnippetOffset: intPtr(0)},
				},
				"synthetic": {{Text: "extra"}},
				"invalid":   {{Text: "invalid", SnippetOffset: intPtr(-1)}},
			}}
			probe := newCacheProbe()
			opts := append(tc.input.options, WithFlatSnippetText(false))
			idx := NewFlatIndex(adapter, probe, opts...)
			check := func() {
				t.Helper()
				hits, err := idx.Search(t.Context(), "query", 2)
				require.NoError(t, err)
				assert.Equal(t, tc.expected.results, hits)
				// A blank result alone cannot show that the index released the text.
				for _, vector := range idx.vectors {
					assert.Equal(t, "", vector.snippet)
				}
			}
			docs := map[string]string{"a": "policy", "b": "synthetic"}
			require.NoError(t, idx.Add(t.Context(), "a", docs["a"]))
			require.NoError(t, idx.Add(t.Context(), "b", docs["b"]))
			check()
			require.NoError(t, idx.Swap(t.Context(), docs))
			check()
			probe.calls = indexingCalls{}
			assert.EqualError(t, idx.Add(t.Context(), "a", "invalid"), tc.expected.err)
			err := idx.Swap(t.Context(), map[string]string{"a": "invalid"})
			assert.EqualError(t, err, tc.expected.err)
			assert.Equal(t, indexingCalls{}, probe.calls)
			check()
		})
	}
}

func TestFlatCacheSnippetTextChanges(t *testing.T) {
	type input struct {
		enabled bool
		reopen  bool
	}
	type expected struct {
		stats   IndexingStats
		results []SearchResult
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	withText := []SearchResult{
		{Id: "a", Score: 1, Snippet: "Visit hours", SnippetLocation: &SnippetLocation{Start: 6}},
		{Id: "b", Score: 0.5, Snippet: "extra"},
	}
	locations := slices.Clone(withText)
	locations[0].Snippet, locations[1].Snippet = "", ""
	config := cacheConfig(t)
	cache := openTestCache(t, config)
	docs := map[string]string{"a": "visit:Visit hours", "b": "extra"}
	// Follow one catalog across changes to both the live handle and the saved file.
	for _, tc := range []testCase{
		{"initial", input{true, false}, expected{cacheStats(2, 0, 0, 2, 2), withText}},
		{"disable", input{false, false}, expected{cacheStats(2, 0, 0, 2, 0), locations}},
		{"restart", input{false, true}, expected{cacheStats(2, 2, 0, 2, 0), locations}},
		{"restore text", input{true, false}, expected{cacheStats(2, 0, 0, 2, 0), withText}},
		{"disable on restart", input{false, true}, expected{cacheStats(2, 0, 0, 2, 0), locations}},
	} {
		t.Log(tc.name)
		if tc.input.reopen {
			require.NoError(t, cache.Close())
			cache = openTestCache(t, config)
		}
		p := newCacheProbe()
		idx := NewFlatIndex(p, p, WithPersistentCache(cache), WithFlatSnippetText(tc.input.enabled))
		require.NoError(t, idx.Swap(t.Context(), docs))
		hits, err := idx.Search(t.Context(), "query", 2)
		require.NoError(t, err)
		assert.Equal(t, tc.expected, expected{idx.IndexingStats(), hits})
		assert.Len(t, p.calls.embedded, tc.expected.stats.ComputedEmbeddings)
	}
}

func TestFlatCacheOmitsBothSnippetSources(t *testing.T) {
	// Neither the explicit snippet nor the fallback text fits the cache file budget.
	config := cacheConfig(t)
	config.MaxBytes = 1024
	docs := map[string]string{
		"a": "visit:" + strings.Repeat("source", 1000),
		"b": strings.Repeat("synthetic", 1000),
	}
	build := func() IndexingStats {
		t.Helper()
		cache := openTestCache(t, config)
		p := newCacheProbe()
		idx := NewFlatIndex(p, p, WithFlatSnippetText(false), WithPersistentCache(cache))
		require.NoError(t, idx.Swap(t.Context(), docs))
		require.NoError(t, cache.Close())
		return idx.IndexingStats()
	}
	assert.Equal(t, cacheStats(2, 0, 0, 2, 2), build())
	assert.Equal(t, cacheStats(2, 2, 0, 2, 0), build())
}

func TestFusedSnippetTextFollowsWinningSource(t *testing.T) {
	type input struct{ keyword, vector bool }
	type expected struct{ first, second string }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	docs := map[string]string{"a": "refund terms", "b": "€ refund policy", "c": "other"}
	adapter := &fixedChunkAdapter{chunksByDoc: map[string][]Chunk{
		docs["a"]: {{Text: "query with prefix", Snippet: "terms", SnippetOffset: intPtr(7)}},
		docs["b"]: {{Text: "query about policy", Snippet: "policy", SnippetOffset: intPtr(11)}},
		docs["c"]: {{Text: "other"}},
	}}
	embedder := newMockEmbedder(map[string][]float32{
		"refund": {1, 0, 0}, "query with prefix": {1, 0, 0},
		"query about policy": {0, 1, 0}, "other": {0, 0, 1},
	})
	search := func(keyword BleveOption, vector FlatOption) []SearchResult {
		t.Helper()
		lexical, err := NewBleveIndex(&testBleveIDFAdapter{}, keyword, WithKneeTruncation(false))
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, lexical.Close()) })
		semantic := NewFlatIndex(adapter, embedder, vector, WithMaxChunks(3))
		idx := NewFusedIndex(&WeightedLinearFuser{
			Weights:          map[string]float64{"keyword": 0.4, "vector": 0.6},
			NormalizeSources: map[string]bool{"keyword": true},
		}, map[string]SearchIndex[string]{"keyword": lexical, "vector": semantic}, nil)
		require.NoError(t, idx.Swap(t.Context(), docs))
		hits, err := idx.Search(t.Context(), "refund", 2)
		require.NoError(t, err)
		return hits
	}
	// One vector win and one keyword win. Keep the exact scores and metadata as controls.
	control := search(WithBleveSnippetText(true), WithFlatSnippetText(true))
	require.Len(t, control, 2)
	require.Equal(t, "a", control[0].Id)
	require.Equal(t, &SnippetLocation{Start: 7}, control[0].SnippetLocation)
	require.Equal(t, "b", control[1].Id)
	require.Equal(t, &SnippetLocation{Field: "content", Start: 4}, control[1].SnippetLocation)
	const highlight = "€ <mark>refund</mark> policy"
	for _, tc := range []testCase{
		{"both", input{true, true}, expected{"terms", highlight}},
		{"vector only", input{false, true}, expected{"terms", ""}},
		{"keyword only", input{true, false}, expected{"", highlight}},
		{"neither", input{false, false}, expected{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := slices.Clone(control)
			want[0].Snippet, want[1].Snippet = tc.expected.first, tc.expected.second
			got := search(WithBleveSnippetText(tc.input.keyword), WithFlatSnippetText(tc.input.vector))
			assert.Equal(t, want, got)
		})
	}
}
