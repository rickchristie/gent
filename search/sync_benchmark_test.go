package search

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Keep the model deterministic. Measure Gent, native lexical indexing and local
// disk work separately from model throughput or network latency.
type catalogModel struct {
	benchmarkModel
	entered chan struct{}
	release chan struct{}
}

func (m *catalogModel) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	vectors, err := m.benchmarkModel.EmbedTextBatch(ctx, []string{text})
	if err != nil {
		return nil, err
	}
	return vectors[0], nil
}

func (m *catalogModel) EmbedTextBatch(ctx context.Context, texts []string) ([][]float32, error) {
	if m.entered != nil {
		close(m.entered)
		m.entered = nil
		select {
		case <-m.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return m.benchmarkModel.EmbedTextBatch(ctx, texts)
}

type benchmarkLexical struct {
	testBleveAdapter
	benchmarkAdapter
}

type measuredPair struct {
	words   *BleveIndex[string]
	vectors *FlatIndex[string]
	fused   *FusedIndex[string]
	cache   *FlatIndexCache
}

func openMeasured(b *testing.B, path string, model *catalogModel) *measuredPair {
	b.Helper()
	var words []BleveOption
	var vectors []FlatOption
	var cache *FlatIndexCache
	var err error
	if path != "" {
		words = append(words, WithBlevePersistentCache(BleveCacheConfig{path, "bench"}))
		cache, err = OpenFlatIndexCache(FlatIndexCacheConfig{Path: path,
			ChunkingVersion: "pipe", EmbeddingVersion: "deterministic-384"})
		require.NoError(b, err)
		vectors = append(vectors, WithPersistentCache(cache))
	}
	lexical, err := NewBleveIndex[string](&benchmarkLexical{}, words...)
	require.NoError(b, err)
	flat := NewFlatIndex[string](benchmarkAdapter{}, model, vectors...)
	fused := NewFusedIndex(&WeightedLinearFuser{
		Weights: map[string]float64{"lex": 0.5, "vec": 0.5},
	}, map[string]SearchIndex[string]{"lex": lexical, "vec": flat}, nil)
	return &measuredPair{lexical, flat, fused, cache}
}

func (p *measuredPair) close(b *testing.B) {
	require.NoError(b, p.words.Close())
	if p.cache != nil {
		require.NoError(b, p.cache.Close())
	}
}

func measuredBytes(b *testing.B, path string) int {
	if path == "" {
		return 0
	}
	var size int
	err := filepath.WalkDir(path, func(name string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || entry.Name() == "checksum" {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		size += int(info.Size())
		return nil
	})
	require.NoError(b, err)
	return size
}

func measuredDocs() map[string]string {
	docs := make(map[string]string, 500)
	for i := range 500 {
		docs[fmt.Sprint(i)] = fmt.Sprintf("rent %[1]d|price %[1]d|visit %[1]d|terms %[1]d", i)
	}
	return docs
}

func BenchmarkCatalogLifecycle(b *testing.B) {
	for _, storage := range []string{"memory", "persistent"} {
		ops := []string{"cold", "warm", "unchanged", "one", "percent", "add", "remove",
			"edit20", "sync20", "remove20"}
		for _, op := range ops {
			if storage == "memory" && op == "warm" {
				continue
			}
			b.Run(storage+"/"+op, func(b *testing.B) {
				b.ReportAllocs()
				b.StopTimer()
				ctx := b.Context()
				var converted, chunked, embedded, growth int
				path := ""
				if storage == "persistent" && op != "cold" {
					path = b.TempDir()
				}
				docs := measuredDocs()
				model := &catalogModel{}
				var pair *measuredPair
				if op != "cold" {
					pair = openMeasured(b, path, model)
					require.NoError(b, pair.fused.Sync(ctx, docs))
				}
				changed := map[string]int{"one": 1, "percent": 5, "edit20": 20, "sync20": 20}[op]
				edits := make(map[string]string)
				var ids []string
				if op == "remove20" {
					for i := range 20 {
						id := fmt.Sprint(i)
						ids = append(ids, id)
						edits[id] = docs[id]
					}
				}
				// Reuse the initial catalog for calibration. Rebuilding it on every fast
				// operation would dominate wall time and retain many temporary indexes.
				for n := 0; n < b.N; n++ {
					switch op {
					case "cold":
						if storage == "persistent" {
							path = b.TempDir()
						}
					case "warm":
						pair.close(b)
					case "add":
						if n > 0 {
							require.NoError(b, pair.fused.Remove("500"))
						}
					case "remove20":
						if n > 0 {
							require.NoError(b, pair.fused.Add(ctx, edits))
						}
					case "remove":
						if n > 0 {
							require.NoError(b, pair.fused.Add(ctx, map[string]string{"0": docs["0"]}))
						}
					}
					for i := range changed {
						id := fmt.Sprint(i)
						docs[id] = fmt.Sprintf(
							"rent %[1]d|price %[1]d|visit %[1]d|terms %[1]d revision %[2]d", i, n,
						)
						edits[id] = docs[id]
					}
					before := measuredBytes(b, path)
					b.StartTimer()
					if op == "warm" || op == "cold" {
						pair = openMeasured(b, path, model)
					}
					var err error
					ready := true
					switch op {
					case "warm":
						ready, err = pair.fused.Load(ctx)
					case "add":
						err = pair.fused.Add(ctx, map[string]string{
							"500": "rent 500|price 500|visit 500|terms 500",
						})
					case "edit20":
						err = pair.fused.Add(ctx, edits)
					case "remove20":
						err = pair.fused.Remove(ids...)
					case "remove":
						err = pair.fused.Remove("0")
					default:
						err = pair.fused.Sync(ctx, docs)
					}
					b.StopTimer()
					require.NoError(b, err)
					require.True(b, ready)
					converted += pair.words.IndexingStats().ProcessedDocuments
					stats := pair.vectors.IndexingStats()
					chunked += stats.ProcessedDocuments
					embedded += stats.ComputedEmbeddings
					growth += measuredBytes(b, path) - before
					if op == "cold" {
						pair.close(b)
					}
				}
				if op != "cold" {
					pair.close(b)
				}
				b.ReportMetric(float64(converted)/float64(b.N), "converted/op")
				b.ReportMetric(float64(chunked)/float64(b.N), "chunked/op")
				b.ReportMetric(float64(embedded)/float64(b.N), "embeddings/op")
				b.ReportMetric(float64(growth)/float64(b.N), "file-growth-B/op")
			})
		}
	}
}

func BenchmarkSearchDuringSync(b *testing.B) {
	for _, name := range []string{"idle", "embedding"} {
		b.Run(name, func(b *testing.B) {
			model := &catalogModel{}
			pair := openMeasured(b, b.TempDir(), model)
			defer pair.close(b)
			ctx := b.Context()
			docs := measuredDocs()
			require.NoError(b, pair.fused.Sync(ctx, docs))
			if name == "embedding" {
				// Stop inside inference. Every measured search must see the published catalog.
				entered := make(chan struct{})
				model.entered, model.release = entered, make(chan struct{})
				docs["0"] += " revised"
				done := make(chan error, 1)
				go func() { done <- pair.fused.Sync(ctx, docs) }()
				select {
				case <-entered:
				case err := <-done:
					b.Fatalf("Sync did not enter inference: %v", err)
				}
				defer func() { close(model.release); require.NoError(b, <-done) }()
			}
			read, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				hits, err := pair.fused.Search(read, "rent", 10)
				if err != nil || len(hits) != 10 {
					b.Fatalf("search got %d hits, %v", len(hits), err)
				}
			}
			b.StopTimer()
		})
	}
}
