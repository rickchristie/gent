//go:build cgo

package search

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/rickchristie/gent/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFlatCacheOnnxIdentity(t *testing.T) {
	type input struct {
		changeModel, changeTokenizer bool
		passage, query               string
		pooling                      PoolingStrategy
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
	warm := expected{stats: cacheStats(1, 1, 0, 1, 0)}
	text := []string{"x"}
	// ONNX owns tokenization. The probe only observes the adapter calls here.
	cold := expected{cacheStats(1, 0, 0, 1, 1), indexingCalls{documents: text}}
	tests := []testCase{
		{"same bytes", input{}, warm},
		{"query prefix", input{query: "ask "}, warm},
		{"passage prefix", input{passage: "passage "}, cold},
		{"pooling", input{pooling: PoolingCLS}, cold},
		{"model replaced at same path", input{changeModel: true}, cold},
		{"tokenizer replaced at same path", input{changeTokenizer: true}, cold},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			model := filepath.Join(t.TempDir(), "model.onnx")
			tokens := filepath.Join(t.TempDir(), "tokenizer.json")
			cfg := cacheConfig(t)
			cfg.EmbeddingVersion = ""
			cache := openTestCache(t, cfg)
			create := func(settings input) Embedder {
				data := quantizedMatMulModel
				if settings.changeModel {
					// Rename an internal tensor, leaving the public shape identical.
					data = bytes.ReplaceAll(data, []byte("scaled"), []byte("mapped"))
					require.NotEqual(t, quantizedMatMulModel, data)
				}
				tokenizer := []byte(`{
  "version": "1.0",
  "model": {"type": "WordLevel", "vocab": {"[UNK]": 0, "x": 1}, "unk_token": "[UNK]"},
  "pre_tokenizer": {"type": "Whitespace"}
}`)
				if settings.changeTokenizer {
					tokenizer = bytes.Replace(tokenizer, []byte(`"x"`), []byte(`"y"`), 1)
				}
				require.NoError(t, os.WriteFile(model, data, 0600))
				require.NoError(t, os.WriteFile(tokens, tokenizer, 0600))
				e, err := NewOnnxEmbedder(common.ModelConfig{
					Model: common.ModelInfo{MaxTokenChunks: 16}, Dimensions: 2,
					InputNames: []string{"input_ids"}, OutputName: "last_hidden_state",
					PassagePrefix: settings.passage, QueryPrefix: settings.query,
					Pooling: settings.pooling,
				}, OnnxOptions{ModelPath: model, TokenizerPath: tokens, NumThreads: 1})
				if errors.Is(err, ErrOnnxUnavailable) {
					t.Skipf("ONNX unavailable: %v", err)
				}
				require.NoError(t, err)
				t.Cleanup(func() { assert.NoError(t, e.Close()) })
				return e
			}
			docs := map[string]string{"id": "x"}
			first := NewFlatIndex(newCacheProbe(), create(input{}), WithPersistentCache(cache))
			require.NoError(t, first.Swap(t.Context(), docs))
			assert.Equal(t, cold.stats, first.IndexingStats())
			require.NoError(t, cache.Close())

			cache = openTestCache(t, cfg)
			p := newCacheProbe()
			second := NewFlatIndex(p, create(tc.input), WithPersistentCache(cache))
			require.NoError(t, second.Swap(t.Context(), docs))
			assert.Equal(t, tc.expected, expected{second.IndexingStats(), p.calls})
		})
	}
}

func TestFlatCacheOnnxPostProcess(t *testing.T) {
	calls := 0
	model := newLifetimeEmbedder(t, func(vector []float32) []float32 {
		calls++
		return vector
	}, 1)
	calls = 0 // Exclude the constructor's warm-up.
	config := cacheConfig(t)
	config.EmbeddingVersion = ""
	cache := openTestCache(t, config)
	docs := map[string]string{"x": "x"}
	index := NewFlatIndex(newCacheProbe(), model, WithPersistentCache(cache))
	require.NoError(t, index.Swap(t.Context(), docs))
	assert.EqualError(t, index.IndexingStats().CacheError,
		"search: cache EmbeddingVersion required for custom embedder or PostProcess")
	assert.Equal(t, 1, calls)
	require.NoError(t, cache.Close())

	config.EmbeddingVersion = "identity-1"
	cache = openTestCache(t, config)
	index = NewFlatIndex(newCacheProbe(), model, WithPersistentCache(cache))
	require.NoError(t, index.Swap(t.Context(), docs))
	assert.Equal(t, cacheStats(1, 0, 0, 1, 1), index.IndexingStats())
	assert.Equal(t, 2, calls)
	require.NoError(t, index.Swap(t.Context(), docs))
	assert.Equal(t, cacheStats(1, 1, 0, 1, 0), index.IndexingStats())
	assert.Equal(t, 2, calls)
}

// Keep model construction and warm-up outside the measured Swap.
func BenchmarkFlatCacheOnnx(b *testing.B) {
	model := testEmbedderForConfig(b, common.ConfigsForModel("multilingual-e5-small")[0])
	b.Cleanup(func() { assert.NoError(b, model.Close()) })
	benchmarkCatalog(b, model, 32, 128)
}
