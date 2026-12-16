package search

import (
	"context"
	"fmt"
	"math"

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
// Document lifecycle (Add/Remove/Swap) is forwarded to ALL sub-indices. Each sub-index uses
// its own adapter to convert the Doc into its native format.
//
// Search fans out to all sub-indices (each with its own topK for overfetching), collects
// results, passes them to the Fuser, and returns the fused ranking.
//
// Updates hold one lock across all subindexes so searches cannot mix update generations.
// Acquisition must observe cancellation: embedding can hold an update lock for a long time.
// The semaphore removes canceled waiters without leaving a goroutine to acquire the lock later.
type FusedIndex[Doc any] struct {
	mu         *semaphore.Weighted
	indexes    map[string]SearchIndex[Doc]
	topKConfig map[string]int
	fuser      Fuser
}

// NewFusedIndex creates a FusedIndex that combines the given sub-indices using the fuser.
// topKConfig sets per-source overfetch limits (how many results to request from each sub-index
// before fusion). If a source is missing from topKConfig, it defaults to 4x the caller's topK.
func NewFusedIndex[Doc any](
	fuser Fuser, indexes map[string]SearchIndex[Doc], topKConfig map[string]int,
) *FusedIndex[Doc] {
	return &FusedIndex[Doc]{mu: semaphore.NewWeighted(fusedIndexPermits),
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

// Add forwards the document to all sub-indices. Fails fast on first error.
func (f *FusedIndex[Doc]) Add(ctx context.Context, id string, doc Doc) error {
	if err := f.mu.Acquire(ctx, fusedIndexPermits); err != nil {
		return err
	}
	defer f.mu.Release(fusedIndexPermits)
	if err := ctx.Err(); err != nil {
		return err
	}
	for name, index := range f.indexes {
		if err := index.Add(ctx, id, doc); err != nil {
			return fmt.Errorf("search: add to %s failed: %w", name, err)
		}
	}
	return nil
}

// Remove forwards the deletion to all sub-indices. Fails fast on first error.
func (f *FusedIndex[Doc]) Remove(id string) error {
	// Remove has no context parameter, so it waits until it owns the update lock.
	if err := f.mu.Acquire(context.Background(), fusedIndexPermits); err != nil {
		return err
	}
	defer f.mu.Release(fusedIndexPermits)
	for name, index := range f.indexes {
		if err := index.Remove(id); err != nil {
			return fmt.Errorf("search: remove from %s failed: %w", name, err)
		}
	}
	return nil
}

// Swap forwards the atomic replacement to all sub-indices. Fails fast on first error.
// It checks each directly registered [FlatIndex] with [WithMaxChunks] before any source
// starts embedding or changes its index. A chunk limit applies to its own source.
//
// For other failures, if the first sub-index succeeds and the second fails, state is
// inconsistent (one index has new data, the other has old data). Recovery path: call
// Swap again with the correct data — Swap replaces the entire index contents, so a
// successful follow-up Swap restores consistency. Add/Remove have the same partial-
// failure risk; Swap is the most reliable recovery mechanism.
func (f *FusedIndex[Doc]) Swap(ctx context.Context, docs map[string]Doc) error {
	if err := f.mu.Acquire(ctx, fusedIndexPermits); err != nil {
		return err
	}
	defer f.mu.Release(fusedIndexPermits)
	if err := ctx.Err(); err != nil {
		return err
	}
	// Source order is unspecified. Prepare all bounded sources first so an oversized
	// catalog cannot spend another source's embedding budget or replace its documents.
	prepared := make(map[string]*flatSwap[Doc])
	for name, index := range f.indexes {
		flat, ok := index.(*FlatIndex[Doc])
		if !ok || flat.maxChunks < 0 {
			continue
		}
		build, err := flat.prepareSwap(ctx, docs)
		if err != nil {
			return fmt.Errorf("search: swap on %s failed: %w", name, err)
		}
		prepared[name] = build
	}
	for name, index := range f.indexes {
		var err error
		if build := prepared[name]; build != nil {
			err = build.finish(ctx)
		} else {
			err = index.Swap(ctx, docs)
		}
		if err != nil {
			return fmt.Errorf("search: swap on %s failed: %w", name, err)
		}
	}
	return nil
}

// Compile-time check.
var _ SearchIndex[any] = (*FusedIndex[any])(nil)
