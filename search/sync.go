package search

import (
	"context"
	"crypto/rand"
	"errors"
	"sync"

	"golang.org/x/sync/semaphore"
)

// SyncIndex reconciles a complete source catalog. A nil map is an error. An empty
// map removes every document. A [DocumentFingerprinter] can eliminate unchanged work.
// After any partial failure, retry Sync with the latest complete catalog.
type SyncIndex[Doc any] interface {
	SearchIndex[Doc]
	Sync(ctx context.Context, documents map[string]Doc) error
}

// LoadableIndex can restore a searchable catalog without source documents or inference.
// A missing or incompatible cache returns false, nil. A damaged cache returns an error.
// Only a true result permits serving the saved catalog. The caller decides if it is fresh.
type LoadableIndex interface {
	Load(ctx context.Context) (loaded bool, err error)
}

var errNilCatalog = errors.New("search: Sync needs a non-nil catalog")

// Keep the same change through preflight and publication. Only Sync and Swap have
// enough source data to certify that two previously different catalogs agree again.
type indexOperation string

const (
	// syncCatalog reconciles the complete source.
	syncCatalog indexOperation = "sync"
	// swapCatalog requests the existing bulk replacement behavior.
	swapCatalog indexOperation = "swap"
	// addDocuments inserts or replaces the supplied IDs.
	addDocuments indexOperation = "add"
	// removeDocuments deletes the supplied IDs.
	removeDocuments indexOperation = "remove"
)

type change[Doc any] struct {
	op   indexOperation
	docs map[string]Doc
	ids  []string
}

// Deduplicate once for all sources. Keep the caller's order and slice intact.
func removal[Doc any](ids []string) change[Doc] {
	if len(ids) < 2 {
		return change[Doc]{op: removeDocuments, ids: ids}
	}
	seen := make(map[string]bool, len(ids))
	unique := make([]string, 0, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	return change[Doc]{op: removeDocuments, ids: unique}
}

func (c change[Doc]) complete() bool {
	return c.op == syncCatalog || c.op == swapCatalog
}

func (c change[Doc]) empty() bool {
	return !c.complete() && len(c.docs) == 0 && len(c.ids) == 0
}

// Both indexes must count the same IDs for the publication. Only a complete
// catalog needs a scan of IDs that the caller did not supply.
func planDocuments[Doc, Entry any](
	ctx context.Context, c change[Doc], current map[string]Entry,
) (total int, removed []string, err error) {
	if c.complete() {
		for id := range current {
			if err := ctx.Err(); err != nil {
				return 0, nil, err
			}
			if _, present := c.docs[id]; !present {
				removed = append(removed, id)
			}
		}
		return len(c.docs), removed, nil
	}
	for _, id := range c.ids {
		if _, present := current[id]; present {
			removed = append(removed, id)
		}
	}
	total = len(current) - len(removed)
	for id := range c.docs {
		if err := ctx.Err(); err != nil {
			return 0, nil, err
		}
		if _, present := current[id]; !present {
			total++
		}
	}
	return total, removed, nil
}

// A generation is a receipt for one publication across the built-in indexes.
// Independently issued receipts must differ even for changes to the same document ID.
type generation [16]byte

func newGeneration() generation {
	var id generation
	rand.Read(id[:])
	return id
}

// Keep writer ownership through preflight, inference and commit. A fused writer
// acquires all its sources in construction order, even if another group renames them.
type indexWriter struct {
	*semaphore.Weighted
	order int
}

var writerOrder struct {
	sync.Mutex
	next int
}

func newIndexWriter() *indexWriter {
	writerOrder.Lock()
	defer writerOrder.Unlock()
	writerOrder.next++
	return &indexWriter{semaphore.NewWeighted(1), writerOrder.next}
}

type indexBuild struct {
	previous generation
	changed  bool
	embed    func(context.Context) error
	commit   func(context.Context, generation) error
}

type backend[Doc any] interface {
	writerLock() *indexWriter
	prepare(context.Context, change[Doc]) (*indexBuild, error)
	restore(context.Context) (generation, bool, error)
}

func updateIndex[Doc any](ctx context.Context, index backend[Doc], c change[Doc]) error {
	if c.empty() {
		return ctx.Err()
	}
	w := index.writerLock()
	if err := w.Acquire(ctx, 1); err != nil {
		return err
	}
	defer w.Release(1)
	build, err := index.prepare(ctx, c)
	if err != nil {
		return err
	}
	if build.embed != nil {
		if err := build.embed(ctx); err != nil {
			return err
		}
	}
	revision := build.previous
	if build.changed {
		revision = newGeneration()
	}
	return build.commit(ctx, revision)
}

func loadIndex[Doc any](ctx context.Context, index backend[Doc]) (bool, error) {
	w := index.writerLock()
	if err := w.Acquire(ctx, 1); err != nil {
		return false, err
	}
	defer w.Release(1)
	_, loaded, err := index.restore(ctx)
	return loaded, err
}
