package search

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Use distinct texts at the proposed catalog size. This counts exact work and
// measures indexing and file I/O. BenchmarkFlatCacheOnnx measures actual inference.
func BenchmarkFlatCache(b *testing.B) {
	benchmarkCatalog(b, benchmarkModel{}, 427, 5979)
}

type benchmarkModel struct{ *mockEmbedder }

func (benchmarkModel) Dimensions() int            { return 384 }
func (benchmarkModel) TokenCount(text string) int { return strings.Count(text, " ") + 1 }

func (benchmarkModel) EmbedTextBatch(_ context.Context, texts []string) ([][]float32, error) {
	vectors := make([][]float32, len(texts))
	for i, text := range texts {
		vector := make([]float32, 384)
		key := sha256.Sum256([]byte(text))
		vector[key[0]] = 1
		vectors[i] = vector
	}
	return vectors, nil
}

type benchmarkAdapter struct{}

func (benchmarkAdapter) Fingerprint(s string) [32]byte { return sha256.Sum256([]byte(s)) }

func (benchmarkAdapter) Chunks(s string, tc TokenCounter, limit int) ([]Chunk, error) {
	parts := strings.Split(s, "|")
	chunks := make([]Chunk, len(parts))
	for i, part := range parts {
		if tc.TokenCount(part) > limit {
			return nil, fmt.Errorf("benchmark passage exceeds %d tokens", limit)
		}
		chunks[i] = Chunk{Text: part}
	}
	return chunks, nil
}

func benchmarkCatalog(b *testing.B, embedder Embedder, documents, chunks int) {
	docs := make(map[string]string, documents)
	body := strings.Repeat("policy ", 233)
	for i := range documents {
		var passages []string
		for j := i; j < chunks; j += documents {
			passages = append(passages, body+strconv.Itoa(j))
		}
		docs[strconv.Itoa(i)] = strings.Join(passages, "|")
	}
	original := docs["0"]
	edit := strings.Replace(original, "policy", "changed", 1)
	type expected struct {
		processed, computed int
	}
	type testCase struct {
		name string
		want expected
	}
	cases := []testCase{
		{"Uncached", expected{documents, chunks}},
		{"Cold", expected{documents, chunks}},
		{"Restart", expected{}},
		{"OneEdit", expected{1, 1}},
		{"Refresh", expected{}},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			docs["0"] = original
			config := cacheConfig(b)
			path := filepath.Join(config.Path, cacheFileName)
			var cache *FlatIndexCache
			open := func() {
				var err error
				cache, err = OpenFlatIndexCache(config)
				if err != nil {
					b.Fatal(err)
				}
			}
			swap := func() IndexingStats {
				options := []FlatOption{WithMaxChunks(chunks)}
				if cache != nil {
					options = append(options, WithPersistentCache(cache))
				}
				index := NewFlatIndex(benchmarkAdapter{}, embedder, options...)
				if err := index.Swap(b.Context(), docs); err != nil {
					b.Fatal(err)
				}
				stats := index.IndexingStats()
				if stats.CacheError != nil {
					b.Fatal(stats.CacheError)
				}
				return stats
			}
			if tc.name != "Cold" && tc.name != "Uncached" {
				open()
				swap()
				if tc.name == "Restart" {
					require.NoError(b, cache.Close())
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				switch tc.name {
				case "Cold", "Restart":
					open()
				case "OneEdit":
					if docs["0"] == original {
						docs["0"] = edit
					} else {
						docs["0"] = original
					}
				}
				stats := swap()
				if stats.TotalChunks != chunks ||
					tc.want != (expected{stats.ProcessedDocuments, stats.ComputedEmbeddings}) {
					b.Fatalf("unexpected work: %+v", stats)
				}
				if tc.name == "Restart" || tc.name == "Cold" {
					b.StopTimer()
					require.NoError(b, cache.Close())
					if tc.name == "Cold" {
						require.NoError(b, os.Remove(path))
					}
					b.StartTimer()
				}
			}
			if cache != nil && tc.name != "Cold" {
				require.NoError(b, cache.Close())
				info, err := os.Stat(path)
				require.NoError(b, err)
				b.ReportMetric(float64(info.Size()), "file-bytes")
			}
			b.ReportMetric(float64(tc.want.processed), "docs-chunked/op")
			b.ReportMetric(float64(tc.want.computed), "embeddings/op")
		})
	}
}
