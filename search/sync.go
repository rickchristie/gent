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
	// addDocument inserts or replaces a single ID.
	addDocument indexOperation = "add"
	// removeDocument deletes a single ID.
	removeDocument indexOperation = "remove"
)

type change[Doc any] struct {
	op   indexOperation
	docs map[string]Doc
	id   string
}

func (c change[Doc]) complete() bool {
	return c.op == syncCatalog || c.op == swapCatalog
}

func (c change[Doc]) removes(id string) bool {
	if !c.complete() {
		return c.op == removeDocument && id == c.id
	}
	_, present := c.docs[id]
	return !present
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
