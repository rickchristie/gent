package search

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/blevesearch/bleve/v2"
	"github.com/blevesearch/bleve/v2/index/scorch"
	"github.com/blevesearch/bleve/v2/mapping"
	blevesearch "github.com/blevesearch/bleve/v2/search"
)

// BleveOption configures a [BleveIndex].
type BleveOption func(*bleveConfig)

type bleveConfig struct {
	cache                             *BleveCacheConfig
	snippetText                       bool
	theoreticalMaxNormalization       bool
	theoreticalMaxConfidenceThreshold float64
	kneeTruncation                    bool
}

func defaultBleveConfig() bleveConfig {
	return bleveConfig{
		snippetText:                       true,
		theoreticalMaxNormalization:       true,
		theoreticalMaxConfidenceThreshold: 0.001,
		kneeTruncation:                    true,
	}
}

// WithBleveSnippetText controls display text for [BleveIndex]. By default, Search returns
// a highlighted fragment or the document ID. Set false to skip highlighting and leave
// [SearchResult.Snippet] empty. Term locations remain available for building fresh context.
// The adapter's mapping still controls which fields Bleve stores.
func WithBleveSnippetText(enabled bool) BleveOption {
	return func(c *bleveConfig) { c.snippetText = enabled }
}

// WithTheoreticalMaxNormalization controls whether BleveIndex computes the theoretical
// maximum BM25 score for each query and attaches it to results as metadata. When enabled
// (the default) and the adapter implements [BleveIDFProvider], the Fuser can normalize BM25
// scores against what's theoretically achievable rather than the observed score range,
// preventing noise amplification when all BM25 scores are near-zero.
func WithTheoreticalMaxNormalization(enabled bool) BleveOption {
	return func(c *bleveConfig) { c.theoreticalMaxNormalization = enabled }
}

// WithTheoreticalMaxConfidenceThreshold sets the minimum BM25 score as a fraction of
// the theoretical maximum. Documents scoring below this fraction are removed from
// BleveIndex search results before they reach the Fuser. Default: 0.001 (0.1%).
//
// # How it works
//
// The theoretical maximum is the highest BM25 score a hypothetically perfect document
// could achieve for this query — one where every query term appears at maximum frequency
// in every searched field. The confidence threshold filters against this ceiling:
//
//	keep document if:  raw_score >= threshold × max_possible
//
// With the default threshold of 0.001, a document must score at least 0.1% of what a
// perfect document would score to survive. Documents below this threshold are considered
// noise — incidental matches on common terms that happen to appear in the query.
//
// Set to 0 to disable the confidence filter (keep all BM25 results regardless of score).
//
// # Tuning guide
//
// The right threshold depends on your corpus size, field structure, and query patterns.
// The theoretical maximum is a loose upper bound — it sums contributions across all
// searched fields and assumes infinite term frequency — so real documents typically score
// 1-30% of the maximum even for good matches. To tune:
//
//  1. Run your score analysis test (e.g., index_test.go) with this threshold set to 0
//  2. For each query, note the BM25 raw score and the theoretical max (from metadata)
//  3. Compute ratio = raw_score / theoretical_max for each result
//  4. Identify the ratio boundary between results you want to keep vs discard
//  5. Set the threshold to that boundary
//
// A threshold that is too high filters legitimate BM25 matches (keyword queries stop
// contributing to fusion). A threshold that is too low lets noise through (common-word
// matches inflate fused scores). When in doubt, start low (0.01) and increase until
// noise queries return empty BM25 results while keyword queries still return matches.
//
// Requires [WithTheoreticalMaxNormalization] to be enabled and the adapter to implement
// [BleveIDFProvider]. Has no effect otherwise.
func WithTheoreticalMaxConfidenceThreshold(threshold float64) BleveOption {
	return func(c *bleveConfig) { c.theoreticalMaxConfidenceThreshold = threshold }
}

// WithKneeTruncation controls whether BleveIndex applies Kneedle-based knee detection
// to search results. When enabled (the default), results below the knee point — where
// scores transition from meaningful matches to noise — are removed. This uses the
// Kneedle algorithm (Satopaa et al., 2011) with sensitivity S=1.0.
//
// Knee truncation runs after the confidence threshold filter, operating only on results
// that already passed the minimum score gate. It detects the natural breakpoint in the
// score distribution rather than using a fixed cutoff.
func WithKneeTruncation(enabled bool) BleveOption {
	return func(c *bleveConfig) { c.kneeTruncation = enabled }
}

// BleveIndex provides full-text search with Bleve's Scorch engine.
//
// Documents are converted to Bleve's format via a [BleveAdapter], which controls the index
// schema, document conversion, and query construction. BleveIndex handles the Bleve lifecycle,
// concurrency, and conversion of Bleve results to [SearchResult].
//
// # Snippet Generation
//
// By default, BleveIndex returns Bleve's native highlighted fragment, including its display
// formatting, or the document ID if no highlight is available. [WithBleveSnippetText] can
// disable both. Matched term locations supply a separate source offset for custom context.
//
// Safe for concurrent use. Writers prepare batches independently of searches.
type BleveIndex[Doc any] struct {
	adapter      BleveAdapter[Doc]
	index        bleve.Index
	config       bleveConfig
	mu           sync.RWMutex // protects the live index and its statistics
	writers      *indexWriter
	store        *bleveStore
	fingerprints map[string]cacheDigest
	revision     generation
	stats        IndexingStats
	cleanup      runtime.Cleanup
	closed       bool
}

// NewMemOnly selects UpsideDown even when the default disk index uses Scorch. An
// empty path tells Scorch to keep segments in memory and start no disk workers.
func newScorchIndex(path string, m mapping.IndexMapping) (bleve.Index, error) {
	return bleve.NewUsing(path, m, scorch.Name, scorch.Name, nil)
}

// NewBleveIndex creates a BleveIndex with the given adapter. The adapter's Mapping() is used
// to initialize the index. With [WithBlevePersistentCache], the constructor reserves the
// directory. Load or the first update opens the catalog with the caller's context.
// Call [BleveIndex.Close] to release the index and stop its workers.
func NewBleveIndex[Doc any](
	adapter BleveAdapter[Doc], opts ...BleveOption,
) (*BleveIndex[Doc], error) {
	cfg := defaultBleveConfig()
	for _, opt := range opts {
		opt(&cfg)
	}
	idx, err := newScorchIndex("", adapter.Mapping())
	if err != nil {
		return nil, fmt.Errorf("search: bleve index creation failed: %w", err)
	}
	b := &BleveIndex[Doc]{adapter: adapter, index: idx, config: cfg, writers: newIndexWriter(),
		fingerprints: make(map[string]cacheDigest)}
	if cfg.cache == nil {
		// Policy and tool searchers own private memory indexes. Scorch runs a worker
		// even without a directory. Stop it when the last owner disappears.
		b.cleanup = runtime.AddCleanup(b, closeMemoryIndex, idx)
		return b, nil
	}
	_, hasFingerprint := adapter.(DocumentFingerprinter[Doc])
	b.store, err = openBleveStore(*cfg.cache, idx.Mapping(), hasFingerprint)
	if err != nil {
		return nil, errors.Join(err, idx.Close())
	}
	return b, nil
}

func closeMemoryIndex(idx bleve.Index) {
	if err := idx.Close(); err != nil {
		log.Printf("search: close memory index: %v", err)
	}
}

// Search returns the top-K most relevant documents for the query. The adapter's Query() builds
// the Bleve query with field-specific boosting; BleveIndex controls the result count via topK.
// Equal scores use ascending document ID order before the limit is applied.
//
// If the adapter implements [BleveIDFProvider], each result's Metadata includes the theoretical
// maximum BM25 score under [TheoreticalMaxKey]. This enables the Fuser to normalize BM25
// scores against what's theoretically achievable rather than the observed score range.
func (b *BleveIndex[Doc]) Search(
	ctx context.Context, queryText string, topK int,
) ([]SearchResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	q, err := b.adapter.Query(queryText)
	if err != nil {
		return nil, fmt.Errorf("search: bleve query build failed: %w", err)
	}

	req := bleve.NewSearchRequestOptions(q, topK, 0, false)
	// Segment order can change on merge. Break ties in Bleve before it discards any hits.
	req.SortBy([]string{"-_score", "_id"})
	if b.config.snippetText {
		req.Highlight = bleve.NewHighlight()
	}
	req.IncludeLocations = true

	var theoreticalMax float64
	b.mu.RLock()
	if b.index == nil {
		b.mu.RUnlock()
		return nil, errRequireSync
	}
	bleveResults, err := b.index.SearchInContext(ctx, req)
	if err == nil && b.config.theoreticalMaxNormalization {
		if provider, ok := b.adapter.(BleveIDFProvider); ok {
			theoreticalMax = b.computeTheoreticalMaxLocked(ctx, queryText, provider)
		}
	}
	b.mu.RUnlock()
	if err != nil {
		return nil, fmt.Errorf("search: bleve search failed: %w", err)
	}

	results := make([]SearchResult, 0, len(bleveResults.Hits))
	for _, hit := range bleveResults.Hits {
		r := SearchResult{
			Id: hit.ID, Score: hit.Score,
			SnippetLocation: matchedTermLocation(hit.Locations),
		}
		if b.config.snippetText {
			r.Snippet = extractSnippet(hit)
		}
		if theoreticalMax > 0 {
			r.Metadata = map[string]any{TheoreticalMaxKey: theoreticalMax}
		}
		results = append(results, r)
	}

	// Confidence filter: remove results scoring below threshold × max_possible.
	if theoreticalMax > 0 && b.config.theoreticalMaxConfidenceThreshold > 0 {
		minScore := b.config.theoreticalMaxConfidenceThreshold * theoreticalMax
		n := 0
		for _, r := range results {
			if r.Score >= minScore {
				results[n] = r
				n++
			}
		}
		results = results[:n]
	}

	// Knee truncation: remove results below the natural breakpoint in score distribution.
	if b.config.kneeTruncation {
		results = KneeTruncate(results, 1.0)
	}

	return results, nil
}

// Load opens the compatible native index and its document fingerprints.
func (b *BleveIndex[Doc]) Load(ctx context.Context) (bool, error) {
	return loadIndex[Doc](ctx, b)
}

// Add inserts or replaces the supplied IDs in one Scorch batch. A matching fingerprint
// skips conversion. Omitted documents stay indexed. A nil or empty map makes no changes.
func (b *BleveIndex[Doc]) Add(ctx context.Context, docs map[string]Doc) error {
	return updateIndex(ctx, b, change[Doc]{op: addDocuments, docs: docs})
}

// Remove deletes the specified documents and fingerprints in one Scorch batch.
func (b *BleveIndex[Doc]) Remove(ids ...string) error {
	return updateIndex(context.Background(), b, removal[Doc](ids))
}

// Swap atomically replaces the entire catalog, converting each document again.
func (b *BleveIndex[Doc]) Swap(ctx context.Context, docs map[string]Doc) error {
	return updateIndex(ctx, b, change[Doc]{op: swapCatalog, docs: docs})
}

// Sync reconciles the complete non-nil catalog in one native batch. Unchanged
// documents need no conversion when the adapter implements [DocumentFingerprinter].
func (b *BleveIndex[Doc]) Sync(ctx context.Context, docs map[string]Doc) error {
	if docs == nil {
		return errNilCatalog
	}
	return updateIndex(ctx, b, change[Doc]{op: syncCatalog, docs: docs})
}

// IndexingStats returns the work for the last published catalog.
func (b *BleveIndex[Doc]) IndexingStats() IndexingStats {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.stats
}

// Close closes Bleve and releases the private directory for its next owner.
func (b *BleveIndex[Doc]) Close() error {
	if err := b.writers.Acquire(context.Background(), 1); err != nil {
		return err
	}
	defer b.writers.Release(1)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil
	}
	b.closed = true
	if b.store == nil {
		b.cleanup.Stop()
	}
	var err error
	if b.index != nil {
		err = b.index.Close()
	}
	if b.store != nil {
		err = errors.Join(err, b.store.close())
	}
	return err
}

const (
	bm25K1 = 1.2
)

// computeTheoreticalMax computes the theoretical maximum BM25 score for the query:
//
//	max_possible = Σ_fields(boost × Σ_terms(IDF(t) × (k₁ + 1)))
//
// where IDF uses Bleve's BM25 formula: ln(1 + (N - df + 0.5) / (df + 0.5)).
//
// Terms with zero doc frequency in ALL fields are excluded (they can't contribute
// to any document's actual score). Returns 0 if the analyzer produces no terms
// or all terms are absent from the index.
// computeTheoreticalMaxLocked reads Bleve internals; callers must hold b.mu.RLock so Swap
// cannot replace and close the index while the reader is being opened.
func (b *BleveIndex[Doc]) computeTheoreticalMaxLocked(
	ctx context.Context, queryText string, provider BleveIDFProvider,
) float64 {
	analyzerName, fields := provider.IDFFields()
	if len(fields) == 0 {
		return 0
	}

	// Get the analyzer from the index mapping.
	indexMapping, ok := b.index.Mapping().(*mapping.IndexMappingImpl)
	if !ok {
		return 0
	}
	analyzer := indexMapping.AnalyzerNamed(analyzerName)
	if analyzer == nil {
		return 0
	}

	// Tokenize the query with the same analyzer the index uses.
	tokens := analyzer.Analyze([]byte(queryText))
	if len(tokens) == 0 {
		return 0
	}

	// Deduplicate terms.
	termSet := make(map[string]struct{}, len(tokens))
	for _, tok := range tokens {
		termSet[string(tok.Term)] = struct{}{}
	}

	// Get index reader for doc frequency lookups.
	advanced, err := b.index.Advanced()
	if err != nil {
		return 0
	}
	reader, err := advanced.Reader()
	if err != nil {
		return 0
	}
	defer reader.Close()

	totalDocs, err := reader.DocCount()
	if err != nil || totalDocs == 0 {
		return 0
	}

	// For each term, sum IDF contributions across all fields (DisjunctionQuery sums
	// scores from matching sub-queries).
	var maxPossible float64
	n := float64(totalDocs)

	// Add in a stable order. A different sum can change the normalized score
	// of the same policy across two searches or after a restart.
	for _, term := range slices.Sorted(maps.Keys(termSet)) {
		var termContrib float64
		for _, field := range fields {
			tfr, err := reader.TermFieldReader(
				ctx, []byte(term), field.Field, false, false, false,
			)
			if err != nil {
				continue
			}
			df := tfr.Count()
			tfr.Close()

			if df == 0 {
				continue
			}

			// BM25 IDF: ln(1 + (N - df + 0.5) / (df + 0.5))
			idf := math.Log(
				1.0 + (n-float64(df)+0.5)/(float64(df)+0.5),
			)
			termContrib += field.Boost * idf * (bm25K1 + 1)
		}
		maxPossible += termContrib
	}
	return maxPossible
}

// extractSnippet returns the first highlighted fragment from Bleve results, or the document
// ID as fallback when no highlights are available.
func extractSnippet(hit *blevesearch.DocumentMatch) string {
	// When a keyword and the body both match, use the same field order as
	// matchedTermLocation. Map order can otherwise change the displayed text.
	for _, field := range slices.Sorted(maps.Keys(hit.Fragments)) {
		for _, fragment := range hit.Fragments[field] {
			trimmed := strings.TrimSpace(fragment)
			if trimmed != "" {
				return trimmed
			}
		}
	}
	return hit.ID
}

// Choose a stable occurrence for source context even when the field has no stored highlight.
func matchedTermLocation(fields blevesearch.FieldTermLocationMap) *SnippetLocation {
	for _, field := range slices.Sorted(maps.Keys(fields)) {
		var first *blevesearch.Location
		for _, occurrences := range fields[field] {
			for _, loc := range occurrences {
				if loc == nil || loc.End <= loc.Start || loc.Start > math.MaxInt {
					continue
				}
				// Each position must fit a Go slice index for the caller to follow this path.
				if len(loc.ArrayPositions) > 0 && slices.Max(loc.ArrayPositions) > math.MaxInt {
					continue
				}
				if first == nil || cmp.Or(
					loc.ArrayPositions.Compare(first.ArrayPositions),
					cmp.Compare(loc.Start, first.Start),
				) < 0 {
					first = loc
				}
			}
		}
		if first != nil {
			result := &SnippetLocation{Field: field, Start: int(first.Start)}
			if first.ArrayPositions != nil {
				result.ArrayPositions = make([]int, len(first.ArrayPositions))
				for i, position := range first.ArrayPositions {
					result.ArrayPositions[i] = int(position)
				}
			}
			return result
		}
	}
	return nil
}

// Compile-time check.
var _ SearchIndex[any] = (*BleveIndex[any])(nil)
