package search

import (
	"context"
	"testing"

	"github.com/blevesearch/bleve/v2"
	"github.com/blevesearch/bleve/v2/mapping"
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
	require.NoError(t, idx.Add(ctx, "billing", "billing payment invoice ledger entries"))
	require.NoError(t, idx.Add(ctx, "notify", "send notification email sms message"))

	results, err := idx.Search(ctx, "payment invoice", 5)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, "billing", results[0].Id)

	// Bleve wraps matched terms in <mark> tags.
	assert.Equal(t,
		`billing <mark>payment</mark> <mark>invoice</mark> ledger entries`,
		results[0].Snippet)
}

func TestBleveIndex_SnippetFallsBackToIDWhenNoHighlight(t *testing.T) {
	// Adapter with Store=false — Bleve can't produce highlights without stored fields.
	noStoreAdapter := &noStoreBleveAdapter{}
	idx, err := NewBleveIndex(noStoreAdapter)
	require.NoError(t, err)
	defer idx.Close()

	ctx := context.Background()
	require.NoError(t, idx.Add(ctx, "my-doc-id", "some searchable content here"))

	results, err := idx.Search(ctx, "searchable", 1)
	require.NoError(t, err)
	require.Len(t, results, 1)

	// No highlights available — should fall back to document ID.
	assert.Equal(t, "my-doc-id", results[0].Snippet)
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
	require.NoError(t, idx.Add(ctx, "policy",
		"cancellation policy allows full refund within thirty days of purchase"))

	results, err := idx.Search(ctx, "cancellation refund", 5)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, "policy", results[0].Id)

	assert.Equal(t,
		"<mark>cancellation</mark> policy allows full <mark>refund</mark> within thirty days of purchase",
		results[0].Snippet)
	assert.Equal(t, intPtr(0), results[0].SnippetOffset)
}

// ============================================================================
// FlatIndex snippet tests
// ============================================================================

func TestFlatIndex_SnippetIsChunkText(t *testing.T) {
	// When a document has one chunk, the snippet is the full chunk text.
	embedder := newMockEmbedder(map[string][]float32{
		"query":           l2norm([]float32{1, 0, 0}),
		"billing entries": l2norm([]float32{0.95, 0.05, 0}),
	})

	idx := NewFlatIndex(&singleChunkAdapter{}, embedder)
	ctx := context.Background()
	require.NoError(t, idx.Add(ctx, "billing", "billing entries"))

	results, err := idx.Search(ctx, "query", 5)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, "billing entries", results[0].Snippet)
}

func TestFlatIndex_SnippetIsBestMatchingChunk(t *testing.T) {
	// When a document has multiple chunks, the snippet is the text of the
	// highest-scoring chunk — not just its ID or any other chunk.
	embedder := newMockEmbedder(map[string][]float32{
		"find refund policy":     l2norm([]float32{1, 0, 0}),
		"section about billing":  l2norm([]float32{0.1, 0.9, 0}),
		"section about refunds":  l2norm([]float32{0.9, 0.1, 0}),
		"section about shipping": l2norm([]float32{0, 0, 1}),
	})

	adapter := &multiChunkAdapter{}
	idx := NewFlatIndex(adapter, embedder)
	ctx := context.Background()

	require.NoError(t, idx.Add(ctx, "policy-doc",
		"section about billing|section about refunds|section about shipping"))

	results, err := idx.Search(ctx, "find refund policy", 5)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, "policy-doc", results[0].Id)
	assert.Equal(t, "section about refunds", results[0].Snippet)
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

	require.NoError(t, idx.Add(ctx, "doc", "old content"))
	require.NoError(t, idx.Add(ctx, "doc", "new content"))

	results, err := idx.Search(ctx, "query", 5)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, "new content", results[0].Snippet)
	assert.Equal(t, intPtr(12), results[0].SnippetOffset)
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

	require.NoError(t, idx.Add(ctx, "old", "old content"))
	require.NoError(t, idx.Swap(ctx, map[string]string{"new": "swapped content"}))

	results, err := idx.Search(ctx, "query", 5)
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, "swapped content", results[0].Snippet)
	assert.Equal(t, intPtr(24), results[0].SnippetOffset)
}

// ============================================================================
// FusedIndex snippet tests
// ============================================================================

func TestFusedIndex_SnippetComesFromHighestContributor(t *testing.T) {
	// The fused snippet should come from the source with the highest weighted contribution.
	// With 0.3 BM25 + 0.7 semantic, semantic's snippet wins when its contribution is higher.
	bm25 := &mockSearchIndex{results: []SearchResult{
		{Id: "billing", Score: 5.0, Snippet: "billing <mark>payment</mark> invoice",
			Metadata: map[string]any{TheoreticalMaxKey: 10.0}, SnippetOffset: intPtr(8)},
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
	assert.Equal(t, (*int)(nil), results[0].SnippetOffset)
}

func TestFusedIndex_SnippetFromBM25WhenItDominates(t *testing.T) {
	// When BM25 has a much higher normalized score, its snippet wins.
	bm25 := &mockSearchIndex{results: []SearchResult{
		{Id: "tool", Score: 28.5, Snippet: "<mark>exact_tool_name</mark>", SnippetOffset: intPtr(0),
			Metadata: map[string]any{TheoreticalMaxKey: 28.5}},
	}}
	semantic := &mockSearchIndex{results: []SearchResult{
		{Id: "tool", Score: 0.3, Snippet: "some vague semantic match", SnippetOffset: intPtr(20)},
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
	assert.Equal(t, intPtr(0), results[0].SnippetOffset)
}

func TestFusedIndex_SnippetFromOnlyMatchingSource(t *testing.T) {
	// Document only found by semantic search — snippet comes from semantic.
	bm25 := &mockSearchIndex{results: []SearchResult{}}
	semantic := &mockSearchIndex{results: []SearchResult{
		{Id: "tool", Score: 0.85, Snippet: "the semantic chunk text", SnippetOffset: intPtr(17)},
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
	require.Len(t, results, 1)
	assert.Equal(t, "the semantic chunk text", results[0].Snippet)
	assert.Equal(t, intPtr(17), results[0].SnippetOffset)
}

// ============================================================================
// SnippetOffset contract tests
// ============================================================================

type fixedChunkAdapter struct {
	chunksByDoc map[string][]Chunk
}

func (a *fixedChunkAdapter) Chunks(doc string, _ TokenCounter, _ int) ([]Chunk, error) {
	return a.chunksByDoc[doc], nil
}

func TestFlatIndex_SnippetOffset(t *testing.T) {
	type input struct {
		chunks []Chunk
	}
	type expected struct {
		results []SearchResult
	}
	type testRow struct {
		name     string
		input    input
		expected expected
	}
	rows := []testRow{
		{
			name: "offset follows winning chunk even when snippets repeat",
			input: input{chunks: []Chunk{
				{Text: "first", Snippet: "same", SnippetOffset: intPtr(0)},
				{Text: "second", Snippet: "same", SnippetOffset: intPtr(40)},
			}},
			expected: expected{results: []SearchResult{
				{Id: "doc", Score: 1, Snippet: "same", SnippetOffset: intPtr(40)},
			}},
		},
		{
			name:  "zero is a valid offset",
			input: input{chunks: []Chunk{{Text: "second", SnippetOffset: intPtr(0)}}},
			expected: expected{results: []SearchResult{
				{Id: "doc", Score: 1, Snippet: "second", SnippetOffset: intPtr(0)},
			}},
		},
		{
			name:     "nil offset stays unavailable",
			input:    input{chunks: []Chunk{{Text: "second"}}},
			expected: expected{results: []SearchResult{{Id: "doc", Score: 1, Snippet: "second"}}},
		},
		{
			name:     "negative offset becomes unavailable",
			input:    input{chunks: []Chunk{{Text: "second", SnippetOffset: intPtr(-5)}}},
			expected: expected{results: []SearchResult{{Id: "doc", Score: 1, Snippet: "second"}}},
		},
		{
			name: "equal scores keep the first chunk offset",
			input: input{chunks: []Chunk{
				{Text: "second", SnippetOffset: intPtr(12)},
				{Text: "tie", SnippetOffset: intPtr(50)},
			}},
			expected: expected{results: []SearchResult{
				{Id: "doc", Score: 1, Snippet: "second", SnippetOffset: intPtr(12)},
			}},
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			idx := NewFlatIndex(&fixedChunkAdapter{
				chunksByDoc: map[string][]Chunk{"doc": row.input.chunks},
			}, newMockEmbedder(map[string][]float32{
				"q": {1, 0, 0}, "first": {0, 1, 0}, "second": {1, 0, 0}, "tie": {1, 0, 0},
			}))
			require.NoError(t, idx.Add(ctx, "doc", "doc"))
			// The index owns a saved value, not the adapter's mutable offset pointer.
			for _, chunk := range row.input.chunks {
				if chunk.SnippetOffset != nil {
					*chunk.SnippetOffset = 999
				}
			}
			results, err := idx.Search(ctx, "q", 1)
			require.NoError(t, err)
			assert.Equal(t, row.expected.results, results)
			for _, result := range results {
				if result.SnippetOffset != nil {
					*result.SnippetOffset = 888
				}
			}
			results, err = idx.Search(ctx, "q", 1)
			require.NoError(t, err)
			assert.Equal(t, row.expected.results, results)
		})
	}
}

// offsetBleveAdapter indexes the same fields with configurable storage and term vectors.
type offsetBleveAdapter struct {
	store       bool
	termVectors bool
}

func (a *offsetBleveAdapter) Mapping() mapping.IndexMapping {
	text := bleve.NewTextFieldMapping()
	text.Analyzer, text.Store, text.IncludeTermVectors = "standard", a.store, a.termVectors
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

func TestBleveIndex_SnippetOffset(t *testing.T) {
	type input struct {
		doc         map[string]any
		store       bool
		termVectors bool
		query       string
	}
	type expected struct {
		snippet string
		offset  *int
	}
	type testRow struct {
		name     string
		input    input
		expected expected
	}
	rows := []testRow{
		{
			name: "matched term starts at zero",
			input: input{
				doc:   map[string]any{"body": "refund policy"},
				store: true, termVectors: true, query: "refund",
			},
			expected: expected{snippet: "<mark>refund</mark> policy", offset: intPtr(0)},
		},
		{
			name: "UTF-8 byte offset differs from the highlight start",
			input: input{
				doc:   map[string]any{"body": "Pembayaran €100 refund"},
				store: true, termVectors: true, query: "refund",
			},
			expected: expected{snippet: "Pembayaran €100 <mark>refund</mark>", offset: intPtr(18)},
		},
		{
			name: "HTML escaping does not change source coordinates",
			input: input{
				doc:   map[string]any{"body": "Terms & conditions <refund> policy."},
				store: true, termVectors: true, query: "refund",
			},
			expected: expected{
				snippet: "Terms &amp; conditions &lt;<mark>refund</mark>&gt; policy.", offset: intPtr(20),
			},
		},
		{
			name: "term vectors work without stored highlights",
			input: input{
				doc: map[string]any{"body": "read refund policy"}, termVectors: true, query: "refund",
			},
			expected: expected{snippet: "doc", offset: intPtr(5)},
		},
		{
			name:     "no term vectors means no offset",
			input:    input{doc: map[string]any{"body": "refund policy"}, store: true, query: "refund"},
			expected: expected{snippet: "doc"},
		},
		{
			name: "unmatched fields do not make the source ambiguous",
			input: input{
				doc:   map[string]any{"title": "Policy", "body": "refund policy"},
				store: true, termVectors: true, query: "refund",
			},
			expected: expected{snippet: "<mark>refund</mark> policy", offset: intPtr(0)},
		},
		{
			name: "multiple matched fields have no offset",
			input: input{
				// Field order is unspecified; both fields must have the same display text.
				doc:   map[string]any{"title": "refund policy", "body": "refund policy"},
				store: true, termVectors: true, query: "refund",
			},
			expected: expected{snippet: "<mark>refund</mark> policy"},
		},
		{
			name: "one array element still needs an element identifier",
			input: input{
				doc:   map[string]any{"tags": []string{"refund guide"}},
				store: true, termVectors: true, query: "refund",
			},
			expected: expected{snippet: "<mark>refund</mark> guide"},
		},
		{
			name: "multiple array elements have no offset",
			input: input{
				doc:   map[string]any{"tags": []string{"checkin", "refund guide"}},
				store: true, termVectors: true, query: "refund",
			},
			expected: expected{snippet: "<mark>refund</mark> guide"},
		},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			idx, err := NewBleveIndex(&offsetBleveAdapter{
				store: row.input.store, termVectors: row.input.termVectors,
			}, WithTheoreticalMaxConfidenceThreshold(0), WithKneeTruncation(false))
			require.NoError(t, err)
			defer idx.Close()
			require.NoError(t, idx.Add(ctx, "doc", row.input.doc))
			results, err := idx.Search(ctx, row.input.query, 1)
			require.NoError(t, err)
			require.Len(t, results, 1)
			assert.Equal(t, row.expected.snippet, results[0].Snippet)
			assert.Equal(t, row.expected.offset, results[0].SnippetOffset)
		})
	}
}
