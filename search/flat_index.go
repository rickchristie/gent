package search

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
)

// ErrChunkLimitExceeded means the proposed index would contain more chunks than
// [WithMaxChunks] allows. Use errors.Is to detect it through a [FusedIndex].
var ErrChunkLimitExceeded = errors.New("search: chunk limit exceeded")

// FlatOption configures a [FlatIndex].
type FlatOption func(*flatConfig)

type flatConfig struct {
	maxChunks   int
	cache       *FlatIndexCache
	snippetText bool
}

// WithFlatSnippetText controls the display text kept with each vector. By default,
// [FlatIndex] uses [Chunk.Snippet] or falls back to [Chunk.Text]. Set false to omit both
// from search results and the persistent cache. Embedding inputs and offsets stay the same.
func WithFlatSnippetText(enabled bool) FlatOption {
	return func(c *flatConfig) { c.snippetText = enabled }
}

// WithMaxChunks limits the total number of chunks in a [FlatIndex]. Swap checks the
// complete catalog before the first embedding request. Add excludes the chunks it replaces.
// A limit of zero permits only empty indexes. A negative limit is a configuration error
// and causes a panic. Omit this option for an unlimited index.
func WithMaxChunks(maxChunks int) FlatOption {
	if maxChunks < 0 {
		panic("search: max chunks must be non-negative")
	}
	return func(c *flatConfig) { c.maxChunks = maxChunks }
}

// storedVector is a single embedded chunk with its parent document ID.
type storedVector struct {
	docID         string
	snippet       string    // text to show in search results
	snippetOffset *int      // optional raw UTF-8 byte start in canonical source
	vector        []float32 // the embedding
}

// FlatIndex provides brute-force vector search using cosine similarity.
//
// Documents are converted to text chunks via a [ChunkAdapter], embedded via an [Embedder], and
// stored in a flat array. Search scans all vectors and returns deduplicated results (one per
// document ID, using the best-matching chunk).
//
// # Performance
//
// Search latency (384-dim, single CPU core):
//   - 1K vectors: < 1ms
//   - 10K vectors: ~5ms
//   - 100K vectors: ~40ms
//
// Embedding latency (single text, CPU): ~15-25ms on t3 (no VNNI), 2-3x faster on c6i
// (Ice Lake with AVX-512 VNNI for INT8 inference).
//
// Cold start re-indexing (~15-20ms per document on t3.small):
//   - 200 tools: ~4 seconds
//   - 500 policies: ~10 seconds
//   - 10K docs: ~3 minutes
//
// # Memory Profile
//
// Each 384-dim float32 vector is 1,536 bytes. With stored chunk text:
//   - 200 tools (200 vectors): ~1 MB
//   - 500 policies (1,500 vectors): ~8 MB
//   - 10K docs (30K vectors): ~150 MB
//   - 100K docs (300K vectors): ~1.5 GB
//
// Safe for concurrent use. Searches read the published vectors under a shared lock.
type FlatIndex[Doc any] struct {
	flatConfig
	adapter  ChunkAdapter[Doc]
	embedder Embedder
	vectors  []storedVector
	mu       sync.RWMutex
	stats    IndexingStats

	// Writers own the catalog. Searches use only the published vector slice.
	writers  *indexWriter
	local    *cachedCatalog
	revision generation
}

// NewFlatIndex creates a FlatIndex. By default, Swap embeds one document at a time
// without retaining the embedding inputs for the entire catalog.
func NewFlatIndex[Doc any](
	adapter ChunkAdapter[Doc], embedder Embedder, options ...FlatOption,
) *FlatIndex[Doc] {
	config := flatConfig{maxChunks: -1, snippetText: true}
	for _, option := range options {
		option(&config)
	}
	f := &FlatIndex[Doc]{flatConfig: config, adapter: adapter, embedder: embedder}
	if f.cache != nil {
		f.writers = f.cache.lock
	} else {
		f.writers = newIndexWriter()
	}
	return f
}

// ChunkCount returns the number of chunks in the published index. Pending and
// rejected updates do not affect the count.
func (f *FlatIndex[Doc]) ChunkCount() int {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return len(f.vectors)
}

// Search returns the top-K most semantically similar documents to the query. Every stored
// vector (every chunk of every document) is scored against the query — no document can be
// missed. When a document has multiple chunks, the best match supplies its score, location
// and optional snippet. This gives one result per document.
// Equal scores use ascending document ID order before the topK limit.
func (f *FlatIndex[Doc]) Search(
	ctx context.Context, query string, topK int,
) ([]SearchResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	queryVec, err := f.embedder.EmbedQuery(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("search: query embedding failed: %w", err)
	}
	if err := validateEmbeddingVector(
		"query", queryVec, f.embedder.Dimensions(),
	); err != nil {
		return nil, fmt.Errorf("search: query embedding shape invalid: %w", err)
	}

	f.mu.RLock()

	type scored struct {
		docID         string
		snippet       string
		snippetOffset *int
		score         float64
	}

	all := make([]scored, len(f.vectors))
	for i, sv := range f.vectors {
		if i%64 == 0 && ctx.Err() != nil {
			f.mu.RUnlock()
			return nil, ctx.Err()
		}
		score, err := cosineSimilarity(queryVec, sv.vector)
		if err != nil {
			f.mu.RUnlock()
			return nil, fmt.Errorf(
				"search: stored vector for %q invalid: %w", sv.docID, err,
			)
		}
		all[i] = scored{
			docID:         sv.docID,
			snippet:       sv.snippet,
			snippetOffset: sv.snippetOffset,
			score:         score,
		}
	}

	f.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Deduplicate: keep best chunk per document ID.
	best := map[string]scored{}
	for i, s := range all {
		if i%64 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if existing, ok := best[s.docID]; !ok || s.score > existing.score {
			best[s.docID] = s
		}
	}

	// Rank the matches before allocating locations. A small top-K query needs only
	// its returned locations, even when every document supplied an offset.
	all = all[:0]
	for _, s := range best {
		all = append(all, s)
	}
	sort.Slice(all, func(i, j int) bool {
		return ranksBefore(all[i].score, all[i].docID, all[j].score, all[j].docID)
	})
	if topK > 0 && len(all) > topK {
		all = all[:topK]
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	results := make([]SearchResult, len(all))
	for i, s := range all {
		results[i] = SearchResult{Id: s.docID, Score: s.score, Snippet: s.snippet}
		if s.snippetOffset != nil {
			results[i].SnippetLocation = &SnippetLocation{Start: *s.snippetOffset}
		}
	}
	return results, nil
}

// Load opens the last compatible catalog. It does no chunking or inference.
func (f *FlatIndex[Doc]) Load(ctx context.Context) (bool, error) {
	return loadIndex[Doc](ctx, f)
}

// Add inserts or replaces a document. It checks the new chunk count before embedding.
// With a cache, a write failure returns an error and keeps the previous live document.
func (f *FlatIndex[Doc]) Add(ctx context.Context, id string, doc Doc) error {
	return updateIndex(ctx, f, change[Doc]{op: addDocument, id: id, docs: map[string]Doc{id: doc}})
}

// Remove deletes all chunks for one ID, including its cached fingerprint.
func (f *FlatIndex[Doc]) Remove(id string) error {
	return updateIndex(context.Background(), f, change[Doc]{op: removeDocument, id: id})
}

// Swap replaces all documents. As before, a cache failure permits an in-memory
// replacement and is visible in [FlatIndex.IndexingStats]. Use Sync for a required write.
func (f *FlatIndex[Doc]) Swap(ctx context.Context, docs map[string]Doc) error {
	return updateIndex(ctx, f, change[Doc]{op: swapCatalog, docs: docs})
}

// Sync reconciles the complete non-nil catalog. It reuses identical embedding inputs
// and skips chunking unchanged documents when the adapter implements [DocumentFingerprinter].
func (f *FlatIndex[Doc]) Sync(ctx context.Context, docs map[string]Doc) error {
	if docs == nil {
		return errNilCatalog
	}
	return updateIndex(ctx, f, change[Doc]{op: syncCatalog, docs: docs})
}

func (f *FlatIndex[Doc]) writerLock() *indexWriter { return f.writers }

func (f *FlatIndex[Doc]) embedBatch(
	ctx context.Context, texts []string, where string,
) ([][]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(texts) == 0 {
		return nil, nil
	}
	embeddings, err := f.embedder.EmbedTextBatch(ctx, texts)
	if err != nil {
		return nil, fmt.Errorf("search: embedding failed%s: %w", where, err)
	}
	if err := validateEmbeddingBatch(
		embeddings, len(texts), f.embedder.Dimensions(),
	); err != nil {
		return nil, fmt.Errorf("search: embedding shape invalid%s: %w", where, err)
	}
	return embeddings, nil
}

// removeLocked removes all vectors for a document ID. Caller must hold f.mu write lock.
// Unused capacity is zeroed to release references.
func (f *FlatIndex[Doc]) removeLocked(id string) {
	n := 0
	for _, sv := range f.vectors {
		if sv.docID != id {
			f.vectors[n] = sv
			n++
		}
	}
	// Zero out unused tail to release memory.
	for i := n; i < len(f.vectors); i++ {
		f.vectors[i] = storedVector{}
	}
	f.vectors = f.vectors[:n]
}

func validateEmbeddingBatch(embeddings [][]float32, chunkCount int, wantDim int) error {
	if len(embeddings) != chunkCount {
		return fmt.Errorf(
			"got %d embeddings for %d chunks", len(embeddings), chunkCount,
		)
	}
	for i, embedding := range embeddings {
		if err := validateEmbeddingVector(
			fmt.Sprintf("chunk %d", i), embedding, wantDim,
		); err != nil {
			return err
		}
	}
	return nil
}

func validateEmbeddingVector(label string, vector []float32, wantDim int) error {
	if wantDim <= 0 {
		return fmt.Errorf("embedder dimensions must be positive, got %d", wantDim)
	}
	if len(vector) != wantDim {
		return fmt.Errorf(
			"%s has dimension %d, want %d", label, len(vector), wantDim,
		)
	}
	return nil
}

// cosineSimilarity computes cosine similarity between two L2-normalized vectors.
// When vectors are L2-normalized, cosine similarity equals the dot product.
func cosineSimilarity(a, b []float32) (float64, error) {
	if len(a) != len(b) {
		return 0, fmt.Errorf(
			"dimension mismatch: got %d and %d", len(a), len(b),
		)
	}
	var dot float32
	for i := range a {
		dot += a[i] * b[i]
	}
	return float64(dot), nil
}

// Validate offsets before spending an embedding request. Capture snippets before the next
// adapter call can reuse its buffers.
func (f *FlatIndex[Doc]) chunkSnippet(id string, i int, chunk Chunk) (string, error) {
	if start := chunk.SnippetOffset; start != nil && *start < 0 {
		return "", fmt.Errorf("search: document %q chunk %d has negative snippet offset %d",
			id, i, *start)
	}
	// Drop text before storing the chunk. The embedding input can include synthetic queries.
	if !f.snippetText {
		return "", nil
	}
	if chunk.Snippet == "" {
		return chunk.Text, nil
	}
	return chunk.Snippet, nil
}

// copyIntPtr detaches pointer ownership so caller mutations cannot alias index/result state.
func copyIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// Compile-time check.
var _ SearchIndex[any] = (*FlatIndex[any])(nil)
