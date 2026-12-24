package search

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

func (f *FlatIndex[Doc]) restore(ctx context.Context) (generation, bool, error) {
	var none generation
	if err := ctx.Err(); err != nil {
		return none, false, err
	}
	c := f.cache
	if c == nil {
		return none, false, nil
	}
	if c.closed {
		return none, false, errCacheClosed
	}
	model, err := c.modelKey(f.embedder)
	if err != nil {
		return none, false, err
	}
	catalog, pos, err := c.read(ctx, model, f.embedder.Dimensions())
	if err != nil {
		return none, false, err
	}
	if catalog == nil {
		return none, false, nil
	}
	if catalog.chunking != f.chunkKey() {
		return none, false, nil
	}
	if f.maxChunks >= 0 && catalog.chunks > f.maxChunks {
		return none, false, fmt.Errorf("%w: maximum %d", ErrChunkLimitExceeded, f.maxChunks)
	}
	vectors, err := catalog.materialize(ctx)
	if err != nil {
		return none, false, err
	}
	c.latest, c.file, c.dirty = catalog, pos, false
	f.mu.Lock()
	defer f.mu.Unlock()
	f.vectors, f.revision = vectors, catalog.revision
	f.stats = IndexingStats{
		TotalDocuments: len(catalog.documents), ReusedDocuments: len(catalog.documents),
		TotalChunks: catalog.chunks, ReusedEmbeddings: catalog.chunks,
	}
	return catalog.revision, true, nil
}

// Apply a validated patch after persistence or while decoding a private cache.
// Keep shared vectors until all replacement chunks have claimed their inputs.
func (c *cachedCatalog) apply(patch *cachedCatalog, removed []string) {
	c.revision = patch.revision
	for key, vector := range patch.vectors {
		c.vectors[key] = vector
	}
	for _, doc := range patch.documents {
		c.chunks += len(doc.chunks)
		for _, chunk := range doc.chunks {
			c.refs[chunk.input]++
		}
	}
	for _, id := range removed {
		c.drop(id)
	}
	for id, doc := range patch.documents {
		c.drop(id)
		c.documents[id] = doc
	}
}

func (c *cachedCatalog) drop(id string) {
	doc := c.documents[id]
	if doc == nil {
		return
	}
	delete(c.documents, id)
	c.chunks -= len(doc.chunks)
	for _, chunk := range doc.chunks {
		key := chunk.input
		c.refs[key]--
		if c.refs[key] == 0 {
			delete(c.refs, key)
			delete(c.vectors, key)
		}
	}
}

// Gather only the vectors that remain reachable. A full file is needed on
// replacement, when compacting the journal, and after a failed best-effort write.
func (b *flatBuild[Doc]) snapshot(ctx context.Context) (*cachedCatalog, error) {
	if b.rebuild {
		if err := b.patch.indexReferences(ctx); err != nil {
			return nil, err
		}
		return b.patch, nil
	}
	full := newCatalog(b.patch.model, b.patch.chunking)
	full.revision = b.patch.revision
	for id, doc := range b.base.documents {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		full.documents[id] = doc
	}
	for _, id := range b.removed {
		delete(full.documents, id)
	}
	for id, doc := range b.patch.documents {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		full.documents[id] = doc
	}
	for _, doc := range full.documents {
		full.chunks += len(doc.chunks)
		for _, chunk := range doc.chunks {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			key := chunk.input
			full.refs[key]++
			if vector := b.patch.vectors[key]; vector != nil {
				full.vectors[key] = vector
			} else {
				full.vectors[key] = b.base.vectors[key]
			}
		}
	}
	return full, ctx.Err()
}

func (c *cachedCatalog) indexReferences(ctx context.Context) error {
	c.refs = make(map[cacheDigest]int, len(c.vectors))
	for _, doc := range c.documents {
		if err := ctx.Err(); err != nil {
			return err
		}
		c.chunks += len(doc.chunks)
		for _, chunk := range doc.chunks {
			c.refs[chunk.input]++
		}
	}
	return ctx.Err()
}

func (c *cachedCatalog) materialize(ctx context.Context) ([]storedVector, error) {
	vectors := make([]storedVector, 0, c.chunks)
	for id, doc := range c.documents {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for i, chunk := range doc.chunks {
			if i%64 == 0 && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			vectors = append(vectors, storedVector{
				id, chunk.snippet, chunk.offset, c.vectors[chunk.input],
			})
		}
	}
	return vectors, ctx.Err()
}

// Prepare full catalog replacements before a fused publication excludes readers.
// For partial updates, retain the published vectors until the journal write succeeds.
func (b *flatBuild[Doc]) prepareVectors(ctx context.Context) error {
	changes := len(b.patch.documents) + len(b.removed)
	// A fresh index has no published generation, even if its cache holds every vector.
	published := b.index.revision != (generation{}) && b.index.revision == b.base.revision
	partial := b.operation == addDocuments || b.operation == removeDocuments
	if !b.rebuild && published && (partial || changes <= 1) {
		return ctx.Err()
	}
	full, err := b.snapshot(ctx)
	if err != nil {
		return err
	}
	vectors, err := full.materialize(ctx)
	if err != nil {
		return err
	}
	b.full, b.vectors = full, vectors
	return nil
}

func (b *flatBuild[Doc]) commit(ctx context.Context, revision generation) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f := b.index
	b.patch.revision = revision
	full := b.full
	if full != nil {
		full.revision = revision
	}
	var err error
	if b.persist {
		err = b.persistChanges(ctx, full)
		if err != nil {
			if b.operation != swapCatalog || ctx.Err() != nil {
				return err
			}
			b.stats.CacheError = errors.Join(b.stats.CacheError, err)
		}
		f.cache.dirty = err != nil
	} else if err := ctx.Err(); err != nil {
		return err
	}
	// From a successful disk commit onward, finish publication even if the caller
	// cancels. The next writer must see exactly the same generation as a restart.
	// If all changed IDs are new, we can append without scanning old vectors.
	appendsOnly := len(b.base.documents)+len(b.patch.documents) == b.stats.TotalDocuments
	if full == nil {
		full = b.base
		full.apply(b.patch, b.removed)
	}
	if b.persist {
		f.cache.latest = full
	} else {
		f.local = full
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if b.full == nil {
		if !appendsOnly {
			// Compact once for the whole batch. DeleteFunc clears the unused tail.
			f.vectors = slices.DeleteFunc(f.vectors, func(v storedVector) bool {
				return b.patch.documents[v.docID] != nil || full.documents[v.docID] == nil
			})
		}
		for id, doc := range b.patch.documents {
			for _, chunk := range doc.chunks {
				f.vectors = append(f.vectors, storedVector{
					id, chunk.snippet, chunk.offset, full.vectors[chunk.input],
				})
			}
		}
	} else {
		f.vectors = b.vectors
	}
	f.revision, f.stats = revision, b.stats
	return nil
}
