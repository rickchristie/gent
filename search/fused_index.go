package search

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"

	"golang.org/x/sync/semaphore"
)

// One permit allows a search; all permits exclude searches and other updates. The capacity is
// a counter, not allocated storage. Queued updates block later readers to prevent starvation.
const fusedIndexPermits = math.MaxInt64

// FusedIndex combines multiple [SearchIndex] implementations using a [Fuser].
//
// Each sub-index is registered with a name that corresponds to entries in the Fuser's
// weight/normalization config and the topK overrides.
//
// Document changes (Add/Remove/Swap/Sync) go to all sources. Each sub-index uses
// its own adapter to convert the Doc into its native format.
//
// Search fans out to all sub-indices (each with its own topK for overfetching), collects
// results, passes them to the Fuser, and returns the fused ranking.
//
// Readers use the last publication while adapters and embedders prepare changes.
// Publication excludes readers. A failed publication can update only some sources.
// Retry Sync with the complete catalog to restore agreement.
type FusedIndex[Doc any] struct {
	mu           *semaphore.Weighted
	writers      *semaphore.Weighted
	names        []string
	prepareNames []string
	indexes      map[string]SearchIndex[Doc]
	topKConfig   map[string]int
	fuser        Fuser
}

// NewFusedIndex creates a FusedIndex that combines the given sub-indices using the fuser.
// topKConfig sets per-source overfetch limits (how many results to request from each sub-index
// before fusion). If a source is missing from topKConfig, it defaults to 4x the caller's topK.
func NewFusedIndex[Doc any](
	fuser Fuser, indexes map[string]SearchIndex[Doc], topKConfig map[string]int,
) *FusedIndex[Doc] {
	names := slices.Sorted(maps.Keys(indexes))
	// An uncapped in-memory Swap embeds each document as it goes. Put every
	// capped source first so those early requests cannot bypass another limit.
	var bounded, other []string
	for _, name := range names {
		if flat, ok := indexes[name].(*FlatIndex[Doc]); ok && flat.maxChunks >= 0 {
			bounded = append(bounded, name)
		} else {
			other = append(other, name)
		}
	}
	return &FusedIndex[Doc]{
		mu: semaphore.NewWeighted(fusedIndexPermits), writers: semaphore.NewWeighted(1),
		names: names, prepareNames: append(bounded, other...),
		indexes: indexes, topKConfig: topKConfig, fuser: fuser}
}

// Search fans out to all sub-indices and fuses the results.
// TODO: parallel fanout — at our scale sequential is <5ms, but this is an easy optimization.
func (f *FusedIndex[Doc]) Search(
	ctx context.Context, query string, topK int,
) ([]SearchResult, error) {
	if err := f.mu.Acquire(ctx, 1); err != nil {
		return nil, err
	}
	defer f.mu.Release(1)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	results := make(map[string][]SearchResult, len(f.indexes))
	for name, index := range f.indexes {
		sourceTopK := f.topKConfig[name]
		if sourceTopK == 0 {
			sourceTopK = topK * 4
		}
		indexResults, err := index.Search(ctx, query, sourceTopK)
		if err != nil {
			return nil, fmt.Errorf("search: %s search failed: %w", name, err)
		}
		results[name] = indexResults
	}
	return f.fuser.Fuse(results, topK)
}

// Add sends the supplied replacements and insertions to each source in one call.
// Omitted IDs stay indexed. A nil or empty map makes no changes.
func (f *FusedIndex[Doc]) Add(ctx context.Context, docs map[string]Doc) error {
	return f.update(ctx, change[Doc]{op: addDocuments, docs: docs})
}

// Remove sends the distinct IDs to each source in one call. No IDs means no change.
func (f *FusedIndex[Doc]) Remove(ids ...string) error {
	return f.update(context.Background(), removal[Doc](ids))
}

// Swap replaces the complete catalog. Each built-in FlatIndex with a chunk limit
// checks the total before any source embeds a document or publishes changes.
func (f *FusedIndex[Doc]) Swap(ctx context.Context, docs map[string]Doc) error {
	return f.update(ctx, change[Doc]{op: swapCatalog, docs: docs})
}

// Sync reconciles a complete catalog. Third-party indexes without [SyncIndex] use Swap.
// As with Swap, changes across sources can partially succeed. Retry with the latest catalog.
func (f *FusedIndex[Doc]) Sync(ctx context.Context, docs map[string]Doc) error {
	if docs == nil {
		return errNilCatalog
	}
	return f.update(ctx, change[Doc]{op: syncCatalog, docs: docs})
}

// Coordinate only Gent's own sources. An application wrapper can override the
// public operations of an embedded index and must receive those calls.
func (f *FusedIndex[Doc]) source(name string) backend[Doc] {
	switch index := f.indexes[name].(type) {
	case *BleveIndex[Doc]:
		return index
	case *FlatIndex[Doc]:
		return index
	default:
		return nil
	}
}

func (f *FusedIndex[Doc]) lock(ctx context.Context) (func(), error) {
	if err := f.writers.Acquire(ctx, 1); err != nil {
		return nil, err
	}
	var locks []*indexWriter
	for _, name := range f.names {
		if source := f.source(name); source != nil {
			locks = append(locks, source.writerLock())
		}
	}
	slices.SortFunc(locks, func(a, b *indexWriter) int { return cmp.Compare(a.order, b.order) })
	held := 0
	release := func() {
		for _, w := range locks[:held] {
			w.Release(1)
		}
		f.writers.Release(1)
	}
	for i, w := range locks {
		if i > 0 && locks[i-1] == w {
			release()
			return nil, fmt.Errorf("search: fused sources must use separate indexes and caches")
		}
		if err := w.Acquire(ctx, 1); err != nil {
			release()
			return nil, err
		}
		held++
	}
	return release, nil
}

// Load checks every source, even after a miss. A hit can still save work on the next
// Sync. Gent sources must have the same receipt. Custom sources own their Load checks.
func (f *FusedIndex[Doc]) Load(ctx context.Context) (bool, error) {
	release, err := f.lock(ctx)
	if err != nil {
		return false, err
	}
	defer release()
	if err := f.mu.Acquire(ctx, fusedIndexPermits); err != nil {
		return false, err
	}
	defer f.mu.Release(fusedIndexPermits)
	ready := len(f.names) > 0
	var first generation
	var failures error
	for _, name := range f.names {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		var ok bool
		var err error
		if source := f.source(name); source != nil {
			var revision generation
			revision, ok, err = source.restore(ctx)
			if first == (generation{}) {
				first = revision
			}
			ready = ready && revision == first && revision != (generation{})
		} else if loader, supported := f.indexes[name].(LoadableIndex); supported {
			ok, err = loader.Load(ctx)
		}
		if err != nil {
			failures = errors.Join(failures, fmt.Errorf("search: load on %s failed: %w", name, err))
		}
		ready = ready && ok
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return ready && failures == nil, failures
}

func (f *FusedIndex[Doc]) update(ctx context.Context, c change[Doc]) error {
	if c.empty() {
		return ctx.Err()
	}
	release, err := f.lock(ctx)
	if err != nil {
		return err
	}
	defer release()
	plans := make(map[string]*indexBuild)
	var first generation
	same, changed := true, false
	// Check all chunk budgets before embedding, including partial replacements.
	for _, name := range f.prepareNames {
		source := f.source(name)
		if source == nil {
			continue
		}
		build, err := source.prepare(ctx, c)
		if err != nil {
			return fmt.Errorf("search: %s on %s failed: %w", c.op, name, err)
		}
		if len(plans) == 0 {
			first = build.previous
		}
		same = same && first == build.previous
		changed = changed || build.changed
		plans[name] = build
	}
	for _, name := range f.names {
		if build := plans[name]; build != nil && build.embed != nil {
			if err := build.embed(ctx); err != nil {
				return fmt.Errorf("search: %s on %s failed: %w", c.op, name, err)
			}
		}
	}
	if err := f.mu.Acquire(ctx, fusedIndexPermits); err != nil {
		return err
	}
	defer f.mu.Release(fusedIndexPermits)
	revision := first
	if changed || !same {
		revision = newGeneration()
	}
	for _, name := range f.names {
		if err := ctx.Err(); err != nil {
			return err
		}
		if build := plans[name]; build != nil {
			// Retrying a subset cannot certify unrelated documents after a partial
			// write. Only a complete reconciliation can issue a new common receipt.
			next := revision
			if !same && !c.complete() {
				next = build.previous
				if build.changed {
					next = newGeneration()
				}
			}
			err = build.commit(ctx, next)
		} else {
			err = c.apply(ctx, f.indexes[name])
		}
		if err != nil {
			return fmt.Errorf("search: %s on %s failed: %w", c.op, name, err)
		}
	}
	return nil
}

func (c change[Doc]) apply(ctx context.Context, index SearchIndex[Doc]) error {
	switch c.op {
	case addDocuments:
		return index.Add(ctx, c.docs)
	case removeDocuments:
		return index.Remove(c.ids...)
	case syncCatalog:
		if incremental, ok := index.(SyncIndex[Doc]); ok {
			return incremental.Sync(ctx, c.docs)
		}
	}
	return index.Swap(ctx, c.docs)
}
