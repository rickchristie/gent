package search

import (
	"context"
	"errors"
	"fmt"

	"github.com/blevesearch/bleve/v2"
)

var errBleveClosed = errors.New("search: Bleve index is closed")

type bleveBuild[Doc any] struct {
	index   *BleveIndex[Doc]
	batch   *bleve.Batch
	stats   IndexingStats
	updated map[string]cacheDigest
	removed []string
}

func (b *BleveIndex[Doc]) writerLock() *indexWriter { return b.writers }

func (b *BleveIndex[Doc]) restore(ctx context.Context) (generation, bool, error) {
	alreadyOpen := b.store != nil && b.store.active
	rev, loaded, err := b.ensureOpen(ctx)
	if alreadyOpen && loaded {
		b.mu.Lock()
		b.stats = IndexingStats{
			TotalDocuments: len(b.fingerprints), ReusedDocuments: len(b.fingerprints),
		}
		b.mu.Unlock()
	}
	return rev, loaded, err
}

// The first update also opens the catalog. A later failed preparation must
// preserve the work counters of the last successful publication.
func (b *BleveIndex[Doc]) ensureOpen(ctx context.Context) (generation, bool, error) {
	var none generation
	if err := ctx.Err(); err != nil {
		return none, false, err
	}
	if b.closed {
		return none, false, errBleveClosed
	}
	if b.store == nil {
		return none, false, nil
	}
	if b.store.active {
		return b.revision, b.revision != none, nil
	}
	idx, revision, docs, err := b.store.open(ctx)
	if err != nil || idx == nil {
		return none, false, err
	}
	if err := b.install(idx, revision, docs); err != nil {
		return none, false, err
	}
	return revision, true, nil
}

func (b *BleveIndex[Doc]) install(
	idx bleve.Index, revision generation, docs map[string]cacheDigest,
) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	old := b.index
	b.index, b.revision, b.fingerprints = idx, revision, docs
	b.store.active = true
	b.stats = IndexingStats{TotalDocuments: len(docs), ReusedDocuments: len(docs)}
	if old == nil {
		return nil
	}
	return old.Close()
}

func (b *BleveIndex[Doc]) prepare(ctx context.Context, c change[Doc]) (*indexBuild, error) {
	_, _, err := b.ensureOpen(ctx)
	var stats IndexingStats
	if err != nil {
		if !c.complete() || ctx.Err() != nil || !errors.Is(err, errBleveDamage) {
			return nil, err
		}
		stats.CacheError = err
	}
	// A partial update cannot reconstruct missing documents from an incompatible index.
	if !c.complete() && b.store != nil && !b.store.active && (b.store.exists || b.index == nil) {
		return nil, errRequireSync
	}
	build := &bleveBuild[Doc]{index: b, stats: stats,
		updated: make(map[string]cacheDigest)}
	if err := build.prepareBatch(ctx, c); err != nil {
		return nil, err
	}
	return &indexBuild{
		previous: b.revision, commit: build.commit,
		changed: b.revision == (generation{}) || len(build.updated)+len(build.removed) > 0,
	}, nil
}

func (u *bleveBuild[Doc]) prepareBatch(ctx context.Context, c change[Doc]) error {
	b := u.index
	if b.index != nil {
		u.batch = b.index.NewBatch()
		return u.collect(ctx, c)
	}
	// The last write failed and no valid catalog could reopen. Prepare the replacement
	// with the original mapping without exposing an empty index to searches.
	tmp, err := newScorchIndex("", b.store.mapping)
	if err != nil {
		return err
	}
	u.batch = tmp.NewBatch()
	return errors.Join(u.collect(ctx, c), tmp.Close())
}

func (u *bleveBuild[Doc]) collect(ctx context.Context, c change[Doc]) error {
	b := u.index
	fingerprinter, canSkip := b.adapter.(DocumentFingerprinter[Doc])
	if c.complete() {
		u.stats.TotalDocuments = len(c.docs)
		for id := range b.fingerprints {
			if err := ctx.Err(); err != nil {
				return err
			}
			if c.removes(id) {
				u.removed = append(u.removed, id)
			}
		}
	} else {
		u.stats.TotalDocuments = len(b.fingerprints)
		_, exists := b.fingerprints[c.id]
		if c.op == removeDocument && exists {
			u.removed = append(u.removed, c.id)
			u.stats.TotalDocuments--
		}
		if c.op == addDocument && !exists {
			u.stats.TotalDocuments++
		}
	}
	for _, id := range u.removed {
		if err := ctx.Err(); err != nil {
			return err
		}
		u.batch.Delete(id)
		if b.store != nil {
			u.batch.DeleteInternal(fingerprintKey(id))
		}
	}
	for id, doc := range c.docs {
		if err := ctx.Err(); err != nil {
			return err
		}
		var key cacheDigest
		if canSkip {
			key = fingerprinter.Fingerprint(doc)
			if err := ctx.Err(); err != nil {
				return err
			}
			if old, ok := b.fingerprints[id]; ok && old == key && c.op != swapCatalog {
				continue
			}
		}
		value, err := b.adapter.Convert(doc)
		if err != nil {
			if c.op == addDocument {
				return fmt.Errorf("search: bleve adapter convert failed: %w", err)
			}
			return fmt.Errorf("search: bleve adapter convert failed for %s: %w", id, err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := u.batch.Index(id, value); err != nil {
			return fmt.Errorf("search: bleve index failed for %s: %w", id, err)
		}
		u.updated[id] = key
		if b.store != nil {
			// The batch retains this value until commit. Allocate it only on a miss.
			frozen := key
			u.batch.SetInternal(fingerprintKey(id), frozen[:])
		}
	}
	u.stats.RemovedDocuments = len(u.removed)
	u.stats.ProcessedDocuments = len(u.updated)
	u.stats.ReusedDocuments = u.stats.TotalDocuments - len(u.updated)
	return ctx.Err()
}

func (u *bleveBuild[Doc]) commit(ctx context.Context, revision generation) error {
	b := u.index
	if err := ctx.Err(); err != nil {
		return err
	}
	// Conversion and all chunk checks must succeed before replacing a stale
	// native index. The new store uses the same mapping as this prepared batch.
	if b.store != nil && !b.store.active {
		idx, err := b.store.create()
		if err != nil {
			return err
		}
		if err := b.install(idx, generation{}, make(map[string]cacheDigest)); err != nil {
			return err
		}
	}
	// Search reads the hits and the document frequencies separately. Keep
	// both reads on the same publication, including on a standalone index.
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if revision != b.revision {
		if b.store != nil {
			u.batch.SetInternal(catalogKey, b.store.receipt(revision, u.stats.TotalDocuments))
		}
		// Bleve commits documents, fingerprints and the receipt in the same transaction.
		// Advance the in-memory comparison keys only when that transaction succeeds.
		if err := b.index.Batch(u.batch); err != nil {
			return b.failedBatch(err)
		}
		for _, id := range u.removed {
			delete(b.fingerprints, id)
		}
		for id, key := range u.updated {
			b.fingerprints[id] = key
		}
		b.revision = revision
	}
	b.stats = u.stats
	return nil
}

// Scorch can publish a segment in memory before its disk write fails. Stop the retry
// worker before unlocking. The next load or update must read the durable fingerprints
// again, even if the caller retries with the exact catalog from before the failure.
func (b *BleveIndex[Doc]) failedBatch(err error) error {
	if b.store == nil {
		return err
	}
	failed := b.index
	b.index, b.fingerprints, b.revision = nil, nil, generation{}
	b.store.active = false
	return errors.Join(err, failed.Close())
}
