package search

import (
	"context"
	"math"
	"testing"

	"github.com/blevesearch/bleve/v2"
	"github.com/blevesearch/bleve/v2/mapping"
	blevesearch "github.com/blevesearch/bleve/v2/search"
	"github.com/blevesearch/bleve/v2/search/query"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// BleveIndex snippet tests
// ============================================================================

// snippetBleveAdapter stores content with highlighting enabled.
type snippetBleveAdapter struct{}

func (a *snippetBleveAdapter) Mapping() mapping.IndexMapping {
	text := bleve.NewTextFieldMapping()
	text.Analyzer = "standard"
	text.Store = true
	text.IncludeInAll = true

	docMapping := bleve.NewDocumentMapping()
	docMapping.AddFieldMappingsAt("content", text)
	indexMapping := bleve.NewIndexMapping()
	indexMapping.DefaultMapping = docMapping
	return indexMapping
}

func (a *snippetBleveAdapter) Convert(doc string) (any, error) {
	return map[string]string{"content": doc}, nil
}

func (a *snippetBleveAdapter) Query(queryText string) (query.Query, error) {
	q := bleve.NewMatchQuery(queryText)
	q.SetField("content")
	return q, nil
}

func TestBleveIndex_SnippetContainsHighlightedTerms(t *testing.T) {
	idx, err := NewBleveIndex(&snippetBleveAdapter{})
	require.NoError(t, err)
	defer idx.Close()

	ctx := context.Background()
	require.NoError(t, idx.Add(ctx, map[string]string{
		"billing": "€100 & billing payment invoice ledger entries",
		"notify":  "send notification email sms message",
	}))

	results, err := idx.Search(ctx, "payment invoice", 5)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, "billing", results[0].Id)

	// Bleve wraps matched terms in <mark> tags.
	assert.Equal(t,
		`€100 &amp; billing <mark>payment</mark> <mark>invoice</mark> ledger entries`,
		results[0].Snippet)
	// The source byte position includes the euro's UTF-8 bytes before HTML escaping.
	assert.Equal(t, &SnippetLocation{Field: "content", Start: 17}, results[0].SnippetLocation)
}

func TestBleveIndex_SnippetFallsBackToIDWhenNoHighlight(t *testing.T) {
	// Adapter with Store=false — Bleve can't produce highlights without stored fields.
	noStoreAdapter := &noStoreBleveAdapter{}
	idx, err := NewBleveIndex(noStoreAdapter)
	require.NoError(t, err)
	defer idx.Close()

	ctx := context.Background()
	require.NoError(t, idx.Add(ctx, map[string]string{"my-doc-id": "some searchable content here"}))

	results, err := idx.Search(ctx, "searchable", 1)
	require.NoError(t, err)
	require.Len(t, results, 1)

	// No highlights available — should fall back to document ID.
	assert.Equal(t, "my-doc-id", results[0].Snippet)
	assert.Equal(t, &SnippetLocation{Field: "content", Start: 5}, results[0].SnippetLocation)
}

// noStoreBleveAdapter uses Store=false so Bleve can't produce highlights.
type noStoreBleveAdapter struct{}

func (a *noStoreBleveAdapter) Mapping() mapping.IndexMapping {
	text := bleve.NewTextFieldMapping()
	text.Analyzer = "standard"
	text.Store = false

	docMapping := bleve.NewDocumentMapping()
	docMapping.AddFieldMappingsAt("content", text)
	indexMapping := bleve.NewIndexMapping()
	indexMapping.DefaultMapping = docMapping
	return indexMapping
}

func (a *noStoreBleveAdapter) Convert(doc string) (any, error) {
	return map[string]string{"content": doc}, nil
}

func (a *noStoreBleveAdapter) Query(queryText string) (query.Query, error) {
	q := bleve.NewMatchQuery(queryText)
	q.SetField("content")
	return q, nil
}

func TestBleveIndex_SnippetWithMultipleMatchedTerms(t *testing.T) {
	idx, err := NewBleveIndex(&snippetBleveAdapter{})
	require.NoError(t, err)
	defer idx.Close()

	ctx := context.Background()
	require.NoError(t, idx.Add(ctx, map[string]string{
		"policy": "cancellation policy allows full refund within thirty days of purchase",
	}))

	results, err := idx.Search(ctx, "cancellation refund", 5)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, "policy", results[0].Id)

	assert.Equal(t,
		"<mark>cancellation</mark> policy allows full <mark>refund</mark> within thirty days of purchase",
		results[0].Snippet)
	assert.Equal(t, &SnippetLocation{Field: "content", Start: 0}, results[0].SnippetLocation)
}

// ============================================================================
// FlatIndex snippet tests
// ============================================================================

type fixedChunkAdapter struct {
	chunksByDoc map[string][]Chunk
}

func (a *fixedChunkAdapter) Chunks(doc string, _ TokenCounter, _ int) ([]Chunk, error) {
	return a.chunksByDoc[doc], nil
}

func TestFlatIndex_SnippetIsChunkText(t *testing.T) {
	// When a document has one chunk, the snippet is the full chunk text.
	embedder := newMockEmbedder(map[string][]float32{
		"query":           l2norm([]float32{1, 0, 0}),
		"billing entries": l2norm([]float32{0.95, 0.05, 0}),
	})

	idx := NewFlatIndex(&singleChunkAdapter{}, embedder)
	ctx := context.Background()
	require.NoError(t, idx.Add(ctx, map[string]string{"billing": "billing entries"}))

	results, err := idx.Search(ctx, "query", 5)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, "billing entries", results[0].Snippet)
	assert.Nil(t, results[0].SnippetLocation)
}

func TestFlatIndex_SnippetIsBestMatchingChunk(t *testing.T) {
	// The best score wins, with the first stored chunk winning a tie.
	// Repeated display text must not hide which source offset was selected.
	embedder := newMockEmbedder(map[string][]float32{
		"find refund policy":     {1, 0, 0},
		"section about billing":  {0, 1, 0},
		"section about refunds":  {1, 0, 0},
		"section about shipping": {1, 0, 0},
	})
	winnerOffset := 0
	adapter := &fixedChunkAdapter{chunksByDoc: map[string][]Chunk{"policy-doc": {
		{Text: "section about billing", Snippet: "same", SnippetOffset: intPtr(40)},
		{Text: "section about refunds", Snippet: "same", SnippetOffset: &winnerOffset},
		{Text: "section about shipping", Snippet: "same", SnippetOffset: intPtr(50)},
	}}}
	idx := NewFlatIndex(adapter, embedder)
	ctx := context.Background()
	require.NoError(t, idx.Add(ctx, map[string]string{"policy-doc": "policy-doc"}))
	// The index saves the offset value, not the adapter's mutable pointer.
	winnerOffset = 999
	results, err := idx.Search(ctx, "find refund policy", 5)
	require.NoError(t, err)
	expected := []SearchResult{{Id: "policy-doc", Score: 1, Snippet: "same",
		SnippetLocation: &SnippetLocation{Start: 0}}}
	require.Equal(t, expected, results)
	// A caller can change its returned offset without changing the index.
	results[0].SnippetLocation.Start = 888
	again, err := idx.Search(ctx, "find refund policy", 5)
	require.NoError(t, err)
	assert.Equal(t, expected, again)
}

func TestFlatIndex_SnippetUpdatesOnReplace(t *testing.T) {
	embedder := newMockEmbedder(map[string][]float32{
		"query":       l2norm([]float32{1, 0, 0}),
		"old content": l2norm([]float32{0.5, 0.5, 0}),
		"new content": l2norm([]float32{0.9, 0.1, 0}),
	})

	idx := NewFlatIndex(&fixedChunkAdapter{chunksByDoc: map[string][]Chunk{
		"old content": {{Text: "old content", SnippetOffset: intPtr(0)}},
		"new content": {{Text: "new content", SnippetOffset: intPtr(12)}},
	}}, embedder)
	ctx := context.Background()

	require.NoError(t, idx.Add(ctx, map[string]string{"doc": "old content"}))
	require.NoError(t, idx.Add(ctx, map[string]string{"doc": "new content"}))

	results, err := idx.Search(ctx, "query", 5)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, "new content", results[0].Snippet)
	assert.Equal(t, &SnippetLocation{Start: 12}, results[0].SnippetLocation)
}

func TestFlatIndex_SnippetAfterSwap(t *testing.T) {
	embedder := newMockEmbedder(map[string][]float32{
		"query":           l2norm([]float32{1, 0, 0}),
		"swapped content": l2norm([]float32{0.9, 0.1, 0}),
	})

	idx := NewFlatIndex(&fixedChunkAdapter{chunksByDoc: map[string][]Chunk{
		"old content":     {{Text: "old content", SnippetOffset: intPtr(0)}},
		"swapped content": {{Text: "swapped content", SnippetOffset: intPtr(24)}},
	}}, embedder)
	ctx := context.Background()

	require.NoError(t, idx.Add(ctx, map[string]string{"old": "old content"}))
	require.NoError(t, idx.Swap(ctx, map[string]string{"new": "swapped content"}))

	results, err := idx.Search(ctx, "query", 5)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, "swapped content", results[0].Snippet)
	assert.Equal(t, &SnippetLocation{Start: 24}, results[0].SnippetLocation)
}

func TestFlatIndex_RejectsNegativeSnippetOffset(t *testing.T) {
	type input struct {
		update func(*FlatIndex[string], context.Context) error
	}
	type expected struct {
		message string
		results []SearchResult
	}
	type testCase struct {
		name  string
		input input
	}
	want := expected{
		message: "search: document \"policy\" chunk 0 has negative snippet offset -1",
		results: []SearchResult{{Id: "policy", Score: 1, Snippet: "original",
			SnippetLocation: &SnippetLocation{Start: 0}}},
	}
	for _, tc := range []testCase{
		{"add", input{func(index *FlatIndex[string], ctx context.Context) error {
			return index.Add(ctx, map[string]string{"policy": "replacement"})
		}}},
		{"swap", input{func(index *FlatIndex[string], ctx context.Context) error {
			return index.Swap(ctx, map[string]string{"policy": "replacement"})
		}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			adapter := &fixedChunkAdapter{chunksByDoc: map[string][]Chunk{
				"original":    {{Text: "original", SnippetOffset: intPtr(0)}},
				"replacement": {{Text: "replacement", SnippetOffset: intPtr(-1)}},
			}}
			embedder := newMockEmbedder(map[string][]float32{
				"original": {1, 0, 0}, "replacement": {0, 1, 0}, "query": {1, 0, 0},
			})
			index := NewFlatIndex(adapter, embedder)
			ctx := context.Background()
			require.NoError(t, index.Add(ctx, map[string]string{"policy": "original"}))
			assert.EqualError(t, tc.input.update(index, ctx), want.message)
			got, err := index.Search(ctx, "query", 1)
			require.NoError(t, err)
			assert.Equal(t, want.results, got)
		})
	}
}

// offsetBleveAdapter indexes the same stored fields with configurable term vectors.
type offsetBleveAdapter struct {
	termVectors bool
}

func (a *offsetBleveAdapter) Mapping() mapping.IndexMapping {
	text := bleve.NewTextFieldMapping()
	text.Analyzer, text.Store, text.IncludeTermVectors = "standard", true, a.termVectors
	document := bleve.NewDocumentMapping()
	for _, field := range []string{"body", "title", "tags"} {
		document.AddFieldMappingsAt(field, text)
	}
	index := bleve.NewIndexMapping()
	index.DefaultMapping = document
	return index
}

func (a *offsetBleveAdapter) Convert(doc map[string]any) (any, error) {
	return doc, nil
}

func (a *offsetBleveAdapter) Query(text string) (query.Query, error) {
	return bleve.NewMatchQuery(text), nil
}

func TestBleveIndex_SnippetLocation(t *testing.T) {
	t.Run("no term vectors means no location", func(t *testing.T) {
		idx, err := NewBleveIndex(&offsetBleveAdapter{},
			WithTheoreticalMaxConfidenceThreshold(0), WithKneeTruncation(false))
		require.NoError(t, err)
		defer func() { assert.NoError(t, idx.Close()) }()
		ctx := context.Background()
		require.NoError(t, idx.Add(ctx, map[string]map[string]any{"doc": {"body": "refund policy"}}))
		results, err := idx.Search(ctx, "refund", 1)
		require.NoError(t, err)
		require.Len(t, results, 1)
		assert.Equal(t, "doc", results[0].Snippet)
		assert.Nil(t, results[0].SnippetLocation)
	})

	t.Run("only the matching field is selected", func(t *testing.T) {
		idx, err := NewBleveIndex(&offsetBleveAdapter{termVectors: true},
			WithTheoreticalMaxConfidenceThreshold(0), WithKneeTruncation(false))
		require.NoError(t, err)
		defer func() { assert.NoError(t, idx.Close()) }()
		ctx := context.Background()
		require.NoError(t, idx.Add(ctx, map[string]map[string]any{
			"doc": {
				"title": "Policy", "body": "refund policy",
			},
		}))
		results, err := idx.Search(ctx, "refund", 1)
		require.NoError(t, err)
		require.Len(t, results, 1)
		assert.Equal(t, "<mark>refund</mark> policy", results[0].Snippet)
		assert.Equal(t, &SnippetLocation{Field: "body", Start: 0}, results[0].SnippetLocation)
	})

	t.Run("multiple matched fields select the first field by name", func(t *testing.T) {
		idx, err := NewBleveIndex(&offsetBleveAdapter{termVectors: true},
			WithTheoreticalMaxConfidenceThreshold(0), WithKneeTruncation(false))
		require.NoError(t, err)
		defer func() { assert.NoError(t, idx.Close()) }()
		ctx := context.Background()
		// Field order is unspecified; both fields must have the same display text.
		require.NoError(t, idx.Add(ctx, map[string]map[string]any{
			"doc": {
				"title": "refund policy", "body": "refund policy",
			},
		}))
		results, err := idx.Search(ctx, "refund", 1)
		require.NoError(t, err)
		require.Len(t, results, 1)
		assert.Equal(t, "<mark>refund</mark> policy", results[0].Snippet)
		assert.Equal(t, &SnippetLocation{Field: "body", Start: 0}, results[0].SnippetLocation)
	})

	t.Run("the location identifies its array element and byte offset", func(t *testing.T) {
		idx, err := NewBleveIndex(&offsetBleveAdapter{termVectors: true},
			WithTheoreticalMaxConfidenceThreshold(0), WithKneeTruncation(false))
		require.NoError(t, err)
		defer func() { assert.NoError(t, idx.Close()) }()
		ctx := context.Background()
		require.NoError(t, idx.Add(ctx, map[string]map[string]any{
			"doc": {
				"tags": [][]string{{"billing"}, {"other", "€ refund guide", "€ refund guide"}},
			},
		}))
		results, err := idx.Search(ctx, "refund", 1)
		require.NoError(t, err)
		require.Len(t, results, 1)
		assert.Equal(t, "€ <mark>refund</mark> guide", results[0].Snippet)
		assert.Equal(t, &SnippetLocation{Field: "tags", ArrayPositions: []int{1, 1}, Start: 4},
			results[0].SnippetLocation)
	})
}

func TestBleveSnippetArrayIndexBounds(t *testing.T) {
	type input struct{ paths []blevesearch.ArrayPositions }
	type expected struct{ location *SnippetLocation }
	type testCase struct {
		name string
		input
		expected
	}
	tests := []testCase{
		{"scalar", input{[]blevesearch.ArrayPositions{nil}},
			expected{&SnippetLocation{Field: "tags", Start: 4}}},
		{"empty path", input{[]blevesearch.ArrayPositions{{}}},
			expected{&SnippetLocation{Field: "tags", ArrayPositions: []int{}, Start: 4}}},
		{"largest index", input{[]blevesearch.ArrayPositions{{1, math.MaxInt}}},
			expected{&SnippetLocation{Field: "tags", ArrayPositions: []int{1, math.MaxInt}, Start: 4}}},
		{"unrepresentable index", input{[]blevesearch.ArrayPositions{{0, math.MaxInt + 1}}},
			expected{nil}},
		{"next usable match", input{[]blevesearch.ArrayPositions{{0, math.MaxInt + 1}, {1, 0}}},
			expected{&SnippetLocation{Field: "tags", ArrayPositions: []int{1, 0}, Start: 4}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// An out-of-range path can come from an index but cannot be built from a Go slice.
			var matches blevesearch.Locations
			for _, path := range tc.paths {
				matches = append(matches, &blevesearch.Location{ArrayPositions: path, Start: 4, End: 10})
			}
			fields := blevesearch.FieldTermLocationMap{"tags": {"refund": matches}}
			assert.Equal(t, tc.location, matchedTermLocation(fields))
		})
	}
}

// ============================================================================
// FusedIndex snippet tests
// ============================================================================

func TestFusedIndex_SnippetComesFromHighestContributor(t *testing.T) {
	// The fused snippet should come from the source with the highest weighted contribution.
	// With 0.3 BM25 + 0.7 semantic, semantic's snippet wins when its contribution is higher.
	bm25 := &mockSearchIndex{results: []SearchResult{
		{Id: "billing", Score: 5.0, Snippet: "billing <mark>payment</mark> invoice",
			Metadata:        map[string]any{TheoreticalMaxKey: 10.0},
			SnippetLocation: &SnippetLocation{Field: "content", Start: 8}},
	}}
	semantic := &mockSearchIndex{results: []SearchResult{
		{Id: "billing", Score: 0.9, Snippet: "billing payment invoice ledger entries"},
	}}

	fuser := &WeightedLinearFuser{
		Weights:          map[string]float64{"bm25": 0.3, "semantic": 0.7},
		NormalizeSources: map[string]bool{"bm25": true, "semantic": false},
	}

	idx := NewFusedIndex(fuser,
		map[string]SearchIndex[string]{"bm25": bm25, "semantic": semantic},
		map[string]int{"bm25": 20, "semantic": 20},
	)

	results, err := idx.Search(context.Background(), "payment", 5)
	require.NoError(t, err)
	require.Len(t, results, 1)

	// BM25 normalized = 5/10 = 0.5, contribution: 0.3 * 0.5 = 0.15
	// Semantic contribution: 0.7 * 0.9 = 0.63 ← higher
	// Snippet should come from semantic (higher contribution).
	assert.Equal(t, "billing payment invoice ledger entries", results[0].Snippet)
	assert.Nil(t, results[0].SnippetLocation)
}

func TestFusedIndex_SnippetFromBM25WhenItDominates(t *testing.T) {
	// When BM25 has a much higher normalized score, its snippet wins.
	bm25 := &mockSearchIndex{results: []SearchResult{
		{Id: "tool", Score: 28.5, Snippet: "<mark>exact_tool_name</mark>",
			SnippetLocation: &SnippetLocation{Field: "name", Start: 0},
			Metadata:        map[string]any{TheoreticalMaxKey: 28.5}},
	}}
	semantic := &mockSearchIndex{results: []SearchResult{
		{Id: "tool", Score: 0.3, Snippet: "some vague semantic match",
			SnippetLocation: &SnippetLocation{Start: 20}},
	}}

	fuser := &WeightedLinearFuser{
		Weights:          map[string]float64{"bm25": 0.3, "semantic": 0.7},
		NormalizeSources: map[string]bool{"bm25": true, "semantic": false},
	}

	idx := NewFusedIndex(fuser,
		map[string]SearchIndex[string]{"bm25": bm25, "semantic": semantic},
		map[string]int{"bm25": 20, "semantic": 20},
	)

	results, err := idx.Search(context.Background(), "exact_tool_name", 5)
	require.NoError(t, err)
	require.Len(t, results, 1)

	// BM25 contribution: 0.3 * 1.0 = 0.3
	// Semantic contribution: 0.7 * 0.3 = 0.21
	// BM25 wins → its snippet is used.
	assert.Equal(t, "<mark>exact_tool_name</mark>", results[0].Snippet)
	assert.Equal(t, &SnippetLocation{Field: "name", Start: 0}, results[0].SnippetLocation)
}

func TestFusedIndex_SnippetFromOnlyMatchingSource(t *testing.T) {
	// Only semantic search found these documents, so it supplies every snippet.
	bm25 := &mockSearchIndex{results: []SearchResult{}}
	semantic := &mockSearchIndex{results: []SearchResult{
		{Id: "tool", Score: 0.85, Snippet: "the semantic chunk text",
			SnippetLocation: &SnippetLocation{Start: 17}},
		{Id: "orthogonal", Score: 0, Snippet: "orthogonal chunk",
			SnippetLocation: &SnippetLocation{Start: 12}},
		{Id: "opposite", Score: -1, Snippet: "opposite chunk",
			SnippetLocation: &SnippetLocation{Start: 8}},
	}}

	fuser := &WeightedLinearFuser{
		Weights:          map[string]float64{"bm25": 0.3, "semantic": 0.7},
		NormalizeSources: map[string]bool{"bm25": true, "semantic": false},
	}

	idx := NewFusedIndex(fuser,
		map[string]SearchIndex[string]{"bm25": bm25, "semantic": semantic},
		map[string]int{"bm25": 20, "semantic": 20},
	)

	results, err := idx.Search(context.Background(), "natural language query", 5)
	require.NoError(t, err)
	require.Len(t, results, 3)
	for i, match := range semantic.results {
		weighted := 0.7 * match.Score
		assert.Equal(t, SearchResult{
			Id: match.Id, Score: weighted, Snippet: match.Snippet,
			SnippetLocation: match.SnippetLocation,
			Metadata: map[string]any{
				"semantic_raw": match.Score, "semantic_normalized": match.Score,
				"semantic_weighted": weighted,
			},
		}, results[i])
	}
}

func TestFusedIndex_SnippetFromTiedSources(t *testing.T) {
	fuser := &WeightedLinearFuser{Weights: map[string]float64{"bm25": 0.5, "semantic": 0.5}}
	keyword := SearchResult{Id: "doc", Score: 1, Snippet: "pay <mark>bill</mark>",
		SnippetLocation: &SnippetLocation{Field: "body", Start: 4}}
	vector := SearchResult{Id: "doc", Score: 1, Snippet: "pay bill",
		SnippetLocation: &SnippetLocation{Start: 0}}
	index := NewFusedIndex(fuser, map[string]SearchIndex[string]{
		"bm25":     &mockSearchIndex{results: []SearchResult{keyword}},
		"semantic": &mockSearchIndex{results: []SearchResult{vector}},
	}, map[string]int{"bm25": 1, "semantic": 1})
	want := []SearchResult{{Id: "doc", Score: 1, Snippet: keyword.Snippet,
		SnippetLocation: &SnippetLocation{Field: "body", Start: 4},
		Metadata: map[string]any{
			"bm25_raw": 1.0, "bm25_normalized": 1.0, "bm25_weighted": 0.5,
			"semantic_raw": 1.0, "semantic_normalized": 1.0, "semantic_weighted": 0.5,
		},
	}}
	for range 64 {
		got, err := index.Search(context.Background(), "bill", 1)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
}
