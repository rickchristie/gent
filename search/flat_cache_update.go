package search

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
)

// A build reads one immutable generation. It owns the replacement until every source
// has passed the chunk limit and every missing embedding has been validated.
type cacheUpdate struct {
	previous *cachedCatalog
	next     *cachedCatalog
	missing  []embeddingBatch
	warning  error
}

type embeddingBatch struct {
	docID  string
	inputs []cacheDigest
	texts  []string
}

func (b *flatSwap[Doc]) prepareCached(ctx context.Context, docs map[string]Doc) error {
	f, u := b.index, b.update
	fingerprinter, canSkip := f.adapter.(DocumentFingerprinter[Doc])
	// Changes to the target or display mode require new chunk records. Identical
	// embedding inputs can still reuse their vectors.
	settings := fmt.Appendf(nil, "%t %q", canSkip, f.cache.config.ChunkingVersion)
	if counter, ok := f.embedder.(PassageCounter); ok {
		settings = fmt.Appendf(settings, " target=%d", counter.OptimalChunkTokens())
	}
	if !f.snippetText {
		settings = append(settings, " locations-only"...)
	}
	u.next.chunking = sha256.Sum256(settings)
	compatible := u.previous != nil && u.next.model == u.previous.model
	if u.previous != nil {
		for id := range u.previous.documents {
			if _, exists := docs[id]; !exists {
				b.stats.RemovedDocuments++
			}
		}
	}
	sameChunker := compatible && u.next.chunking == u.previous.chunking
	unchanged := sameChunker && b.stats.RemovedDocuments == 0
	for id, doc := range docs {
		if err := ctx.Err(); err != nil {
			return err
		}
		var fingerprint cacheDigest
		if canSkip {
			fingerprint = fingerprinter.Fingerprint(doc)
		}
		if canSkip && sameChunker {
			entry := u.previous.documents[id]
			if entry != nil && entry.fingerprint == fingerprint {
				if err := b.countChunks(len(entry.chunks)); err != nil {
					return err
				}
				u.next.documents[id] = entry
				b.stats.ReusedDocuments++
				continue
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
		if err := b.prepareDocument(ctx, id, fingerprint, chunks, compatible); err != nil {
			return err
		}
		// Without fingerprints the adapter must run. Identical output can still
		// avoid a disk write, even after the process restarts.
		unchanged = unchanged && !canSkip && u.sameChunks(id)
		b.stats.ProcessedDocuments++
	}
	if unchanged {
		// Keep the exact generation so publication can skip a full disk write.
		u.next = u.previous
	}
	return ctx.Err()
}

func (u *cacheUpdate) sameChunks(id string) bool {
	old := u.previous.documents[id]
	if old == nil {
		return false
	}
	return slices.EqualFunc(old.chunks, u.next.documents[id].chunks, func(a, b cachedChunk) bool {
		sameOffset := a.offset == b.offset ||
			(a.offset != nil && b.offset != nil && *a.offset == *b.offset)
		return a.input == b.input && a.snippet == b.snippet && sameOffset
	})
}

func (b *flatSwap[Doc]) countChunks(n int) error {
	if limit := b.index.maxChunks; limit >= 0 && n > limit-b.stats.TotalChunks {
		return fmt.Errorf("%w: maximum %d", ErrChunkLimitExceeded, limit)
	}
	b.stats.TotalChunks += n
	return nil
}

func (b *flatSwap[Doc]) prepareDocument(
	ctx context.Context, id string, fingerprint cacheDigest, chunks []Chunk, compatible bool,
) error {
	u := b.update
	doc := &cachedDocument{fingerprint: fingerprint, chunks: make([]cachedChunk, len(chunks))}
	batch := embeddingBatch{docID: id}
	for i, chunk := range chunks {
		if err := ctx.Err(); err != nil {
			return err
		}
		snippet, err := b.index.chunkSnippet(id, i, chunk)
		if err != nil {
			return err
		}
		key := sha256.Sum256([]byte(chunk.Text))
		doc.chunks[i] = cachedChunk{key, snippet, copyIntPtr(chunk.SnippetOffset)}
		if compatible && u.previous.vectors[key] != nil {
			continue
		}
		if _, pending := u.next.vectors[key]; pending {
			continue
		}
		// Reserve the input once across all documents, including this batch.
		u.next.vectors[key] = nil
		batch.inputs = append(batch.inputs, key)
		batch.texts = append(batch.texts, chunk.Text)
	}
	u.next.documents[id] = doc
	if len(batch.inputs) != 0 {
		u.missing = append(u.missing, batch)
	}
	return nil
}

func (b *flatSwap[Doc]) embedMissing(ctx context.Context) error {
	u := b.update
	for i, batch := range u.missing {
		vectors, err := b.index.embedBatch(ctx, batch.texts, " for "+batch.docID)
		if err != nil {
			return err
		}
		for j, key := range batch.inputs {
			u.next.vectors[key] = vectors[j]
		}
		b.stats.ComputedEmbeddings += len(vectors)
		u.missing[i] = embeddingBatch{}
	}
	b.stats.ReusedEmbeddings = b.stats.TotalChunks - b.stats.ComputedEmbeddings

	// Add and Remove rearrange the published slice in place. Each generation needs
	// its own slice, but can share immutable snippets, offsets and vector storage.
	b.vectors = make([]storedVector, 0, b.stats.TotalChunks)
	for id, doc := range u.next.documents {
		for i, chunk := range doc.chunks {
			if i%64 == 0 && ctx.Err() != nil {
				return ctx.Err()
			}
			key := chunk.input
			vector := u.next.vectors[key]
			if vector == nil {
				// Carry forward only inputs referenced by the new catalog.
				vector = u.previous.vectors[key]
				u.next.vectors[key] = vector
			}
			b.vectors = append(b.vectors, storedVector{
				docID: id, snippet: chunk.snippet, snippetOffset: chunk.offset, vector: vector,
			})
		}
	}
	return ctx.Err()
}
