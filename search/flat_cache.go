package search

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sync/semaphore"
)

// DocumentFingerprinter lets a [ChunkAdapter] skip chunking unchanged documents.
// Include every field that affects text, snippet, order or offset, including derived
// fields such as category names. Use a stable digest with unambiguous field boundaries.
// Without this method, Swap still reuses vectors for identical embedding inputs.
type DocumentFingerprinter[Doc any] interface {
	Fingerprint(doc Doc) [sha256.Size]byte
}

// FlatIndexCacheConfig identifies a single catalog. Use a separate directory for each
// catalog. The file contains vectors and, by default, readable snippets. Protect it like
// the source even when [WithFlatSnippetText] disables text.
type FlatIndexCacheConfig struct {
	// Path is a private local directory. Gent creates it if necessary.
	Path string
	// ChunkingVersion identifies the adapter and its settings. Change it when a
	// document can produce different chunks from the same fingerprint.
	ChunkingVersion string
	// EmbeddingVersion identifies a custom embedder's model revision, tokenizer
	// and document processing. Gent derives this identity for [NewOnnxEmbedder].
	// Supply a version for any custom PostProcess function, including its settings.
	EmbeddingVersion string
	// MaxBytes bounds a single cache file on read and write. Zero uses 256 MiB.
	// A replacement temporarily needs space for both files. Use [WithMaxChunks]
	// to bound the number of chunks in the index itself.
	MaxBytes int
}

// IndexingStats describes the last successful [FlatIndex.Swap]. Add and Remove only
// change the live index. They do not change the cache or these statistics.
type IndexingStats struct {
	TotalDocuments     int
	ReusedDocuments    int
	ProcessedDocuments int
	// RemovedDocuments counts IDs in the previous cache that the caller omitted.
	// It is zero when no previous catalog was available.
	RemovedDocuments int

	TotalChunks int
	// ReusedEmbeddings includes duplicate inputs in the same build.
	ReusedEmbeddings   int
	ComputedEmbeddings int

	// CacheError reports a cache read, identity or persistence failure. The published
	// index is usable. An empty directory or model change is a normal cache miss.
	CacheError error
}

// IndexingStats returns the statistics published with the most recent successful Swap.
func (f *FlatIndex[Doc]) IndexingStats() IndexingStats {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.stats
}

// WithPersistentCache enables incremental [FlatIndex.Swap], also through [FusedIndex].
// Each Swap still takes the complete current catalog. Reuse the same handle when building
// a new index while an earlier generation serves searches.
func WithPersistentCache(cache *FlatIndexCache) FlatOption {
	if cache == nil {
		panic("search: persistent cache must not be nil")
	}
	return func(c *flatConfig) { c.cache = cache }
}

// FlatIndexCache shares an immutable catalog across builds. Use one handle per directory.
// Only disk I/O and publication need exclusive access. Embedding and searches do not.
type FlatIndexCache struct {
	config FlatIndexCacheConfig
	lock   *semaphore.Weighted
	latest *cachedCatalog
	dirty  bool
	closed bool
}

// OpenFlatIndexCache opens the cache directory. The first Swap reads the file with
// the caller's context. A missing or damaged file can always be rebuilt from documents.
func OpenFlatIndexCache(config FlatIndexCacheConfig) (*FlatIndexCache, error) {
	if config.Path == "" || config.ChunkingVersion == "" {
		return nil, errors.New("search: cache Path and ChunkingVersion are required")
	}
	if config.MaxBytes < 0 {
		return nil, errors.New("search: cache MaxBytes must be non-negative")
	}
	if config.MaxBytes == 0 {
		config.MaxBytes = 256 << 20
	}
	path, err := filepath.Abs(config.Path)
	if err != nil {
		return nil, fmt.Errorf("search: cache path: %w", err)
	}
	if err := os.MkdirAll(path, 0700); err != nil {
		return nil, fmt.Errorf("search: open cache directory: %w", err)
	}
	config.Path = path
	return &FlatIndexCache{config: config, lock: semaphore.NewWeighted(1)}, nil
}

// Close releases the shared catalog. Published indexes keep their vectors. Further
// swaps on this handle use ordinary indexing and report a cache error.
func (c *FlatIndexCache) Close() error {
	if err := c.lock.Acquire(context.Background(), 1); err != nil {
		return err
	}
	defer c.lock.Release(1)
	c.closed = true
	c.latest = nil
	return nil
}

type cacheDigest = [sha256.Size]byte

// Keep chunking separate from embedding. A new splitter can still produce a known
// passage. A different tokenizer can change both boundaries and vector values.
type cachedCatalog struct {
	model     cacheDigest
	chunking  cacheDigest
	documents map[string]*cachedDocument
	vectors   map[cacheDigest][]float32
}

type cachedDocument struct {
	fingerprint cacheDigest
	chunks      []cachedChunk
}

type cachedChunk struct {
	input   cacheDigest
	snippet string
	offset  *int
}

var errCacheClosed = errors.New("search: flat index cache is closed")

func (c *FlatIndexCache) modelKey(embedder Embedder) (cacheDigest, error) {
	var identity cacheDigest
	needsVersion := true
	if model, ok := embedder.(interface{ cacheIdentity() (cacheDigest, bool) }); ok {
		identity, needsVersion = model.cacheIdentity()
	}
	if needsVersion && c.config.EmbeddingVersion == "" {
		return cacheDigest{}, errors.New(
			"search: cache EmbeddingVersion required for custom embedder or PostProcess")
	}
	// Older entries can pair the hash of a complete input with a vector for its prefix.
	// Invalidate vectors too, even for applications that wrap the ONNX embedder.
	return sha256.Sum256(fmt.Appendf(nil, "full-input-v1 %x %q %d %d", identity,
		c.config.EmbeddingVersion, embedder.Dimensions(), embedder.MaxTokens())), nil
}

func (c *FlatIndexCache) begin(ctx context.Context, embedder Embedder) (*cacheUpdate, error) {
	model, err := c.modelKey(embedder)
	if err != nil {
		return &cacheUpdate{warning: err}, ctx.Err()
	}
	if err := c.lock.Acquire(ctx, 1); err != nil {
		return nil, err
	}
	defer c.lock.Release(1)
	if c.closed {
		return &cacheUpdate{warning: errCacheClosed}, nil
	}
	var warning error
	if c.latest == nil {
		c.latest, warning = c.read(ctx, model, embedder.Dimensions())
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	return &cacheUpdate{
		previous: c.latest, warning: warning,
		next: &cachedCatalog{
			model: model, documents: make(map[string]*cachedDocument),
			vectors: make(map[cacheDigest][]float32),
		},
	}, nil
}

func (c *FlatIndexCache) publish(ctx context.Context, next *cachedCatalog) error {
	if err := c.lock.Acquire(ctx, 1); err != nil {
		return err
	}
	defer c.lock.Release(1)
	if c.closed {
		return errCacheClosed
	}
	if next == c.latest && !c.dirty {
		return nil
	}
	err := c.write(ctx, next)
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	// Keep a usable in-memory catalog on disk failure. An unchanged refresh must
	// retry the write, even when every document was a hit.
	c.latest, c.dirty = next, err != nil
	return err
}
