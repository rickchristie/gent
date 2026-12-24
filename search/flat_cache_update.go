package search

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
)

// Only the writer touches these maps. Readers hold immutable vector and snippet
// data through their own published slices. A patch owns only the changes until
// validation, inference and the required disk write have all succeeded.
type flatBuild[Doc any] struct {
	index     *FlatIndex[Doc]
	operation indexOperation
	base      *cachedCatalog
	patch     *cachedCatalog
	full      *cachedCatalog
	vectors   []storedVector
	removed   []string
	missing   []embeddingBatch
	stats     IndexingStats
	persist   bool
	rebuild   bool
}

type embeddingBatch struct {
	docID  string
	inputs []cacheDigest
	texts  []string
}

func newCatalog(model, chunking cacheDigest) *cachedCatalog {
	return &cachedCatalog{
		model: model, chunking: chunking, documents: make(map[string]*cachedDocument),
		vectors: make(map[cacheDigest][]float32), refs: make(map[cacheDigest]int),
	}
}

// Chunk records depend on the splitter and display settings. A different splitter
// can still reuse vectors for identical inputs if the model identity matches.
func (f *FlatIndex[Doc]) chunkKey() cacheDigest {
	_, canSkip := f.adapter.(DocumentFingerprinter[Doc])
	var version string
	if f.cache != nil {
		version = f.cache.config.ChunkingVersion
	}
	settings := fmt.Appendf(nil, "%t %q", canSkip, version)
	if counter, ok := f.embedder.(PassageCounter); ok {
		settings = fmt.Appendf(settings, " target=%d", counter.OptimalChunkTokens())
	}
	if !f.snippetText {
		settings = append(settings, " locations-only"...)
	}
	return sha256.Sum256(settings)
}

func (f *FlatIndex[Doc]) prepare(ctx context.Context, c change[Doc]) (*indexBuild, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b := &flatBuild[Doc]{index: f, operation: c.op}
	if err := b.begin(ctx, c.complete()); err != nil {
		return nil, err
	}
	if err := b.collect(ctx, c); err != nil {
		return nil, err
	}
	changed := len(b.patch.documents)+len(b.removed) > 0
	return &indexBuild{
		previous: b.base.revision,
		changed:  b.base.revision == (generation{}) || b.rebuild || changed,
		embed:    b.embedMissing, commit: b.commit,
	}, nil
}

func (b *flatBuild[Doc]) begin(ctx context.Context, complete bool) error {
	f := b.index
	var model cacheDigest
	if cache := f.cache; cache != nil {
		var err error
		model, err = cache.modelKey(f.embedder)
		if cache.closed {
			err = errCacheClosed
		}
		if err != nil {
			if b.operation != swapCatalog {
				return err
			}
			b.stats.CacheError = err
		} else {
			b.persist = true
			if cache.latest == nil {
				cache.latest, cache.file, err = cache.read(ctx, model, f.embedder.Dimensions())
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if err != nil && !complete {
					return err
				}
				b.stats.CacheError = err
			}
			b.base = cache.latest
			if !complete && cache.file.exists && cache.latest == nil {
				return errRequireSync
			}
		}
	} else {
		b.base = f.local
	}
	b.patch = newCatalog(model, f.chunkKey())
	if b.base == nil {
		b.base = newCatalog(model, b.patch.chunking)
		b.rebuild = true
		return nil
	}
	b.rebuild = b.base.model != model || b.base.chunking != b.patch.chunking
	if b.rebuild && !complete {
		return errRequireSync
	}
	return nil
}

func (b *flatBuild[Doc]) plan(ctx context.Context, c change[Doc]) error {
	base := b.base
	total, removed, err := planDocuments(ctx, c, base.documents)
	if err != nil {
		return err
	}
	b.stats.TotalDocuments = total
	b.removed = removed
	if !c.complete() {
		// Free the old chunks for every replacement before counting any new ones.
		// A growing document can use space released by a later ID in the same map.
		b.stats.TotalChunks = base.chunks
		for _, id := range removed {
			b.stats.TotalChunks -= len(base.documents[id].chunks)
		}
		for id := range c.docs {
			if old := base.documents[id]; old != nil {
				b.stats.TotalChunks -= len(old.chunks)
			}
		}
	}
	b.stats.RemovedDocuments = len(b.removed)
	return b.countChunks(0)
}

func (b *flatBuild[Doc]) collect(ctx context.Context, c change[Doc]) error {
	if err := b.plan(ctx, c); err != nil {
		return err
	}
	// The caller chooses the size of each Add. Submit its missing inputs together.
	// For complete catalogs, keep the size of each request to one document.
	var batch embeddingBatch
	for id, doc := range c.docs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := b.collectOne(ctx, id, doc, &batch); err != nil {
			return err
		}
		if c.op == addDocuments || len(batch.inputs) == 0 {
			continue
		}
		batch.docID = id
		if c.op == swapCatalog && !b.persist && b.index.maxChunks < 0 {
			if err := b.embed(ctx, batch); err != nil {
				return err
			}
		} else {
			b.missing = append(b.missing, batch)
		}
		batch = embeddingBatch{}
	}
	if len(batch.inputs) > 0 {
		b.missing = append(b.missing, batch)
	}
	b.stats.ReusedDocuments = b.stats.TotalDocuments - b.stats.ProcessedDocuments
	return ctx.Err()
}

func (b *flatBuild[Doc]) collectOne(
	ctx context.Context, id string, doc Doc, batch *embeddingBatch,
) error {
	f := b.index
	var fingerprint cacheDigest
	fingerprinter, canSkip := f.adapter.(DocumentFingerprinter[Doc])
	old := b.base.documents[id]
	// An uncached Swap is a fresh build. Keep its one-document memory bound.
	fresh := b.operation == swapCatalog && !b.persist
	if canSkip {
		fingerprint = fingerprinter.Fingerprint(doc)
		if err := ctx.Err(); err != nil {
			return err
		}
		if !fresh && !b.rebuild && old != nil && old.fingerprint == fingerprint {
			return b.countChunks(len(old.chunks))
		}
	}
	chunks, err := f.adapter.Chunks(doc, f.embedder, f.embedder.MaxTokens())
	if err != nil {
		return fmt.Errorf("search: chunk adapter failed for %s: %w", id, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := b.countChunks(len(chunks)); err != nil {
		return err
	}
	b.stats.ProcessedDocuments++
	entry := &cachedDocument{fingerprint: fingerprint, chunks: make([]cachedChunk, len(chunks))}
	for i, chunk := range chunks {
		if err := ctx.Err(); err != nil {
			return err
		}
		snippet, err := f.chunkSnippet(id, i, chunk)
		if err != nil {
			return err
		}
		key := sha256.Sum256([]byte(chunk.Text))
		entry.chunks[i] = cachedChunk{key, snippet, copyIntPtr(chunk.SnippetOffset)}
		if !fresh && b.base.model == b.patch.model && b.base.vectors[key] != nil {
			if b.rebuild {
				b.patch.vectors[key] = b.base.vectors[key]
			}
			continue
		}
		if _, pending := b.patch.vectors[key]; pending && !fresh {
			continue
		}
		// Reserve the input once across all documents, including this batch.
		b.patch.vectors[key] = nil
		batch.inputs = append(batch.inputs, key)
		batch.texts = append(batch.texts, chunk.Text)
	}
	// Without fingerprints the adapter must run. Identical output still avoids a write.
	if !canSkip && !fresh && !b.rebuild && old != nil && sameChunks(old, entry) {
		return nil
	}
	b.patch.documents[id] = entry
	return nil
}

func sameChunks(old, next *cachedDocument) bool {
	return slices.EqualFunc(old.chunks, next.chunks, func(a, b cachedChunk) bool {
		sameOffset := a.offset == b.offset ||
			(a.offset != nil && b.offset != nil && *a.offset == *b.offset)
		return a.input == b.input && a.snippet == b.snippet && sameOffset
	})
}

func (b *flatBuild[Doc]) countChunks(n int) error {
	if limit := b.index.maxChunks; limit >= 0 && n > limit-b.stats.TotalChunks {
		return fmt.Errorf("%w: maximum %d", ErrChunkLimitExceeded, limit)
	}
	b.stats.TotalChunks += n
	return nil
}

func (b *flatBuild[Doc]) embed(ctx context.Context, batch embeddingBatch) error {
	where := ""
	if b.operation != addDocuments {
		where = " for " + batch.docID
	}
	vectors, err := b.index.embedBatch(ctx, batch.texts, where)
	if err != nil {
		return err
	}
	for i, key := range batch.inputs {
		b.patch.vectors[key] = vectors[i]
	}
	b.stats.ComputedEmbeddings += len(vectors)
	return ctx.Err()
}

func (b *flatBuild[Doc]) embedMissing(ctx context.Context) error {
	for i, batch := range b.missing {
		if err := b.embed(ctx, batch); err != nil {
			return err
		}
		b.missing[i] = embeddingBatch{}
	}
	b.stats.ReusedEmbeddings = b.stats.TotalChunks - b.stats.ComputedEmbeddings
	return b.prepareVectors(ctx)
}

var errRequireSync = errors.New("search: incompatible cache, call Sync with the full catalog")
