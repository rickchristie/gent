//go:build cgo

package search

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rickchristie/gent/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The tokenizer pads and truncates at two tokens. The model accepts four. Its only
// nonzero token is "x", so a lost suffix is observable without a network or a download.
func shortTokenizerModel(t *testing.T) Embedder {
	t.Helper()
	model, err := NewOnnxEmbedder(common.ModelConfig{
		Model: common.ModelInfo{MaxTokenChunks: 4}, Dimensions: 2, Pooling: common.PoolingMean,
		QueryPrefix: "ask ", PassagePrefix: "doc ", OptimalChunkTokens: 3,
		InputNames: []string{"input_ids"}, OutputName: "last_hidden_state",
	}, OnnxOptions{
		ModelData: quantizedMatMulModel, TokenizerPath: "testdata/short-tokenizer.json",
		NumThreads: 1,
	})
	if errors.Is(err, ErrOnnxUnavailable) {
		t.Skipf("ONNX unavailable: %v", err)
	}
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, model.Close()) })
	return model
}

func TestCompleteOnnxInput(t *testing.T) {
	model := shortTokenizerModel(t)
	ctx := t.Context()
	// Token "x" contributes [64770, 32640]. The model averages in float32 before
	// normalization, so the exact vector depends on the number of active tokens.
	known := func(tokens float32) []float32 {
		x, y := 64770/tokens, 32640/tokens
		norm := float32(math.Hypot(float64(x), float64(y)))
		return []float32{x / norm, y / norm}
	}
	const tooLong = "search: embedding input exceeds model capacity: received 5 tokens, maximum 4"
	type input struct {
		body string
	}
	type expected struct {
		count  int
		vector []float32
		err    string
	}
	type testCase struct {
		name string
		input
		expected
	}
	tests := []testCase{
		{"below target", input{"x"}, expected{1, known(2), ""}},
		{"above tokenizer limit", input{"other x"}, expected{2, known(3), ""}},
		{"at model limit", input{"other other x"}, expected{3, known(4), ""}},
		{"without suffix", input{"other other"}, expected{2, []float32{0, 0}, ""}},
		{"over model limit", input{"other other x x"}, expected{4, nil, tooLong}},
		{"nul", input{"other\x00x"}, expected{-1, nil, "search: embedding input contains NUL"}},
		{"malformed", input{"other\xffx"},
			expected{-1, nil, "search: embedding input must be valid UTF-8"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.count, model.TokenCount(tc.body))
			passage, passageErr := model.EmbedText(ctx, tc.body)
			query, queryErr := model.EmbedQuery(ctx, tc.body)
			batch, batchErr := model.EmbedTextBatch(ctx, []string{"x", tc.body, "other"})
			assert.Equal(t, tc.vector, passage)
			assert.Equal(t, tc.vector, query)
			if tc.err == "" {
				assert.NoError(t, passageErr)
				assert.NoError(t, queryErr)
				assert.NoError(t, batchErr)
				assert.Equal(t, [][]float32{known(2), tc.vector, {0, 0}}, batch)
				return
			}
			assert.Nil(t, batch)
			assert.EqualError(t, passageErr, tc.err)
			assert.EqualError(t, queryErr, tc.err)
			assert.EqualError(t, batchErr, "search: batch embed failed at index 1: "+tc.err)
			for _, err := range []error{passageErr, queryErr, batchErr} {
				assert.Equal(t, tc.err == tooLong, errors.Is(err, ErrInputTooLong))
			}
		})
	}
	chunker := MarkdownChunker{}
	chunks, err := chunker.ChunkForEmbedding("other other x", "", model)
	require.NoError(t, err)
	start, end := 0, len("other other ")
	assert.Equal(t, []Chunk{
		{Text: "other other", SnippetOffset: &start}, {Text: "x", SnippetOffset: &end},
	}, chunks)
}

// v0.20.0 built this file with shortTokenizerModel's exact settings, the fingerprint
// SHA-256 of "other other x x", and a single unmodified chunk. It stored the vector for
// "doc other" under the complete input. Neither fingerprint nor vector reuse is safe.
func TestTruncatedCacheCannotBypassInputLimit(t *testing.T) {
	ctx := t.Context()
	model := shortTokenizerModel(t)
	cfg := FlatIndexCacheConfig{Path: t.TempDir(), ChunkingVersion: "probe"}
	old, err := os.ReadFile("testdata/flat-truncated-v0.20.0.bin")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(cfg.Path, cacheFileName), old, 0600))
	cache := openTestCache(t, cfg)
	index := NewFlatIndex(newCacheProbe(), model, WithPersistentCache(cache))
	const long = "other other x x"
	const limit = "search: embedding input exceeds model capacity: received 5 tokens, maximum 4"
	const failure = "search: batch embed failed at index 0: " + limit
	replace := func() {
		err := index.Swap(ctx, map[string]string{"id": long})
		assert.ErrorIs(t, err, ErrInputTooLong)
		assert.EqualError(t, err, "search: embedding failed for id: "+failure)
	}
	replace()
	assert.Equal(t, 0, index.ChunkCount())
	assert.Equal(t, old, readCacheFile(t, cfg))
	require.NoError(t, index.Swap(ctx, map[string]string{"id": "x"}))
	before := readCacheFile(t, cfg)
	want, err := index.Search(ctx, "x", 1)
	require.NoError(t, err)
	require.Len(t, want, 1)
	replace()
	err = index.Add(ctx, map[string]string{"id": long})
	assert.ErrorIs(t, err, ErrInputTooLong)
	assert.EqualError(t, err, "search: embedding failed: "+failure)
	hits, err := index.Search(ctx, long, 1)
	assert.Nil(t, hits)
	assert.ErrorIs(t, err, ErrInputTooLong)
	assert.EqualError(t, err, "search: query embedding failed: "+limit)
	got, err := index.Search(ctx, "x", 1)
	require.NoError(t, err)
	assert.Equal(t, want, got)
	assert.Equal(t, before, readCacheFile(t, cfg))
	// The last successful build rejected the old file and embedded the full short input.
	cold := cacheStats(1, 0, 0, 1, 1)
	cold.CacheError = errCacheDamaged
	assert.Equal(t, cold, index.IndexingStats())
}

func TestEmbeddingInstalledModels(t *testing.T) {
	t.Run("E5 special tokens and uninterrupted text", func(t *testing.T) {
		e := testEmbedderForConfig(t, *common.FindConfig("multilingual-e5-small"))
		t.Cleanup(func() { assert.NoError(t, e.Close()) })
		counter := e.(PassageCounter)
		const ending = "不得退款"
		text := strings.Repeat("租", 650) + ending
		n, err := counter.PassageTokenCount(text)
		require.NoError(t, err)
		assert.Equal(t, 658, n)
		chunker := MarkdownChunker{ChunkOverlap: 48}
		chunks, err := chunker.ChunkForEmbedding(text, "", e)
		require.NoError(t, err)
		require.Len(t, chunks, 2)
		var source strings.Builder
		for _, chunk := range chunks {
			body := chunk.Snippet
			if body == "" {
				body = chunk.Text
			}
			assert.Equal(t, source.Len(), *chunk.SnippetOffset)
			source.WriteString(body)
			n, err := counter.PassageTokenCount(chunk.Text)
			require.NoError(t, err)
			assert.LessOrEqual(t, n, 512)
			_, err = e.EmbedText(t.Context(), chunk.Text)
			require.NoError(t, err)
		}
		assert.Equal(t, text, source.String())
		// The old four-byte overlap estimate produced a 576-token second input.
		first, second := strings.Repeat("租", 380), strings.Repeat("住", 506)
		sourceText := strings.Join([]string{first, second}, "\n")
		chunks, err = chunker.ChunkForEmbedding(sourceText, "", e)
		require.NoError(t, err)
		start, next := 0, len(first)+1
		assert.Equal(t, []Chunk{
			{Text: first, SnippetOffset: &start}, {Text: second, SnippetOffset: &next},
		}, chunks)
		atLimit := strings.Repeat("house ", 507)
		_, err = e.EmbedText(t.Context(), atLimit)
		require.NoError(t, err)
		_, err = e.EmbedText(t.Context(), atLimit+"house ")
		assert.EqualError(t, err,
			"search: embedding input exceeds model capacity: received 513 tokens, maximum 512")
		_, err = e.EmbedQuery(t.Context(), strings.Repeat("house ", 509)+"yes")
		assert.EqualError(t, err,
			"search: embedding input exceeds model capacity: received 515 tokens, maximum 512")
	})
	t.Run("MiniLM retains suffix after token 128", func(t *testing.T) {
		e := testEmbedderForConfig(t, *common.FindConfig("all-MiniLM-L6-v2"))
		t.Cleanup(func() { assert.NoError(t, e.Close()) })
		body := strings.Repeat("house ", 170)
		yes, no := body+"Refund allowed.", body+"Refund forbidden."
		assert.Equal(t, 176, e.TokenCount(yes))
		pair, err := e.EmbedTextBatch(t.Context(), []string{yes, no})
		require.NoError(t, err)
		require.Len(t, pair, 2)
		assert.NotEqual(t, pair[0], pair[1])
	})
	t.Run("Bekko sees the complete input", func(t *testing.T) {
		e := testEmbedderForConfig(t, *common.FindConfig("bekko-embedding-v1-a8m"))
		t.Cleanup(func() { assert.NoError(t, e.Close()) })
		text := strings.Repeat("house ", 9500) + "Refund allowed."
		assert.Equal(t, 9505, e.TokenCount(text))
		vec, err := e.EmbedText(t.Context(), text)
		assert.Nil(t, vec)
		assert.EqualError(t, err,
			"search: embedding input exceeds model capacity: received 9505 tokens, maximum 8192")
	})
}
