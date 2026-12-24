// Package search provides generic search infrastructure for Go applications.
//
// It is a leaf package with no knowledge of LLM agents, tools, or policies.
// Consumers (like Gent's toolchain.SearchChain) use the generic interfaces with
// domain-specific adapters.
//
// # Core Types
//
//   - [SearchIndex] — generic interface for storing and retrieving documents by relevance.
//   - [FlatIndex] — brute-force vector search via an [Embedder] and [ChunkAdapter].
//   - [BleveIndex] — BM25 full-text search via Bleve and [BleveAdapter].
//   - [FusedIndex] — composes multiple SearchIndex implementations via a [Fuser].
//
// # Usage
//
//	// Create a FlatIndex for semantic search
//	flatIdx := search.NewFlatIndex[MyDoc](chunkAdapter, embedder)
//
//	// Create a BleveIndex for BM25 search
//	bleveIdx, err := search.NewBleveIndex[MyDoc](bleveAdapter)
//
//	// Compose into a FusedIndex
//	fusedIdx := search.NewFusedIndex[MyDoc](fuser,
//	    map[string]search.SearchIndex[MyDoc]{"bm25": bleveIdx, "semantic": flatIdx},
//	    map[string]int{"bm25": 20, "semantic": 20},
//	)
//
//	if err := fusedIdx.Add(ctx, map[string]MyDoc{"doc-1": myDoc}); err != nil {
//	    return err
//	}
//	results, err := fusedIdx.Search(ctx, "my query", 5)
package search

import (
	"cmp"
	"context"
)

// SnippetLocation identifies the start of a search match in UTF-8 bytes.
// For Bleve, Field names the indexed field. ArrayPositions gives its zero-based indexes from
// the outermost array to the innermost. An empty path denotes a scalar.
// For FlatIndex, Field is empty and Start refers to the adapter's canonical source.
type SnippetLocation struct {
	Field          string
	ArrayPositions []int
	Start          int
}

// SearchResult is the output of any SearchIndex.Search() call.
type SearchResult struct {
	// Id uniquely identifies the matched document.
	Id string

	// Score is the relevance score. Semantics depend on the index type:
	//
	//   - FlatIndex: cosine similarity in [-1.0, 1.0] (practically [0.0, 1.0]).
	//     Interpretation: 0.9+ = near-identical meaning, 0.5-0.7 = clearly related,
	//     0.2-0.35 = noise floor (shared language structure), <0.2 = unrelated.
	//     Meaningful retrieval results typically have scores > 0.3.
	//
	//   - BleveIndex: BM25 score (unbounded, query-dependent). A score of 28.5 from
	//     one query is not comparable to 3.8 from another — the absolute value is
	//     meaningless across queries. You cannot threshold on raw BM25 scores. This is
	//     why BM25 scores must be normalized before fusion with cosine similarity.
	//
	//   - FusedIndex: fused score, depends on Fuser implementation. With
	//     WeightedLinearFuser and weights summing to 1.0, output is in [0, 1].
	Score float64

	// Snippet is display context from the winning search source. By default, FlatIndex
	// returns the adapter's snippet or chunk text and BleveIndex returns a highlighted
	// fragment or the document ID. [WithFlatSnippetText] and [WithBleveSnippetText] can
	// leave it empty without changing SnippetLocation.
	Snippet string

	// SnippetLocation points to the start of a matched Bleve term or a FlatIndex chunk snippet.
	// Bleve selects its display highlight separately. A nil location means the start is unknown.
	SnippetLocation *SnippetLocation

	// Metadata contains additional information about the search result. For FusedIndex, the
	// WeightedLinearFuser populates per-source scores:
	//   - "bm25_raw": raw BM25 score before normalization
	//   - "bm25_normalized": BM25 score after normalization
	//   - "bm25_weighted": BM25 contribution (weight × normalized)
	//   - "semantic_raw": raw cosine similarity score
	//   - "semantic_weighted": semantic contribution (weight × raw)
	//
	// These enable debugging and analysis of search quality.
	Metadata map[string]any
}

// Apply the same order before the source and fusion limits. Once a source drops a tied
// document, the fuser cannot recover it. Compare scores exactly, with no rounding.
func ranksBefore(scoreA float64, idA string, scoreB float64, idB string) bool {
	if order := cmp.Compare(scoreA, scoreB); order != 0 {
		return order > 0
	}
	return idA < idB
}

// SearchIndex stores documents of type Doc and retrieves them by relevance.
//
// Implementations must be safe for concurrent use.
//
// The generic type parameter Doc allows different consumers to index different document types
// (e.g., tools, policies) through the same interface, with type-specific adapters handling
// conversion to each backend's native format.
type SearchIndex[Doc any] interface {
	// Search returns the top-K most relevant documents for the query.
	Search(ctx context.Context, query string, topK int) ([]SearchResult, error)

	// Add inserts or replaces the supplied IDs together. Omitted documents stay indexed.
	// A nil or empty map makes no changes. Treat the map and documents as read-only.
	Add(ctx context.Context, docs map[string]Doc) error

	// Remove deletes the supplied IDs together. Missing and repeated IDs have no extra
	// effect. No IDs means no change. Treat the caller's slice as read-only.
	Remove(ids ...string) error

	// Swap replaces the entire catalog in one publication, including removal of
	// omitted IDs. Use it to install a new tool registry without exposing intermediate
	// states. See [SyncIndex] to reconcile a catalog while reusing unchanged documents.
	Swap(ctx context.Context, docs map[string]Doc) error
}
