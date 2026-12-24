package search

import (
	"context"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Record the document boundaries as well as the texts. A bounded build must check
// every document before it sends even a single batch to the embedder.
type chunkTrace struct {
	*mockEmbedder
	documents []string
	batches   [][]string
	seen      []int
	onChunk   func() error
}

func (p *chunkTrace) Chunks(doc string, counter TokenCounter, limit int) ([]Chunk, error) {
	p.documents = append(p.documents, doc)
	if p.onChunk != nil {
		if err := p.onChunk(); err != nil {
			return nil, err
		}
	}
	return (&multiChunkAdapter{}).Chunks(doc, counter, limit)
}

func (p *chunkTrace) EmbedTextBatch(ctx context.Context, texts []string) ([][]float32, error) {
	p.batches = append(p.batches, texts)
	p.seen = append(p.seen, len(p.documents))
	return p.mockEmbedder.EmbedTextBatch(ctx, texts)
}

func TestFlatIndexChunkLimit(t *testing.T) {
	type input struct {
		options []FlatOption
		docs    map[string]string
	}
	type expected struct {
		documents []string
		batches   [][]string
		seen      []int
		count     int
		results   []SearchResult
		err       string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	docs := map[string]string{"rent": "price|deposit", "tour": "visit"}
	results := []SearchResult{
		{Id: "rent", Score: 1, Snippet: "deposit"},
		{Id: "tour", Score: 0, Snippet: "visit"},
	}
	documents := []string{"price|deposit", "visit"}
	batches := [][]string{{"price", "deposit"}, {"visit"}}
	tests := []testCase{
		{"unlimited embeds as it goes", input{nil, docs},
			expected{documents, batches, []int{1, 2}, 3, results, ""}},
		{"exact fit", input{[]FlatOption{WithMaxChunks(3)}, docs},
			expected{documents, batches, []int{2, 2}, 3, results, ""}},
		{"large limit", input{[]FlatOption{WithMaxChunks(math.MaxInt)}, docs},
			expected{documents, batches, []int{2, 2}, 3, results, ""}},
		{"each document fits but the catalog does not", input{[]FlatOption{WithMaxChunks(2)}, docs},
			expected{documents: documents, results: []SearchResult{},
				err: "search: chunk limit exceeded: maximum 2"}},
		{"one oversized document",
			input{[]FlatOption{WithMaxChunks(1)}, map[string]string{"rent": "price|deposit"}},
			expected{documents: []string{"price|deposit"}, results: []SearchResult{},
				err: "search: chunk limit exceeded: maximum 1"}},
		{"zero budget", input{[]FlatOption{WithMaxChunks(0)}, map[string]string{"tour": "visit"}},
			expected{documents: []string{"visit"}, results: []SearchResult{},
				err: "search: chunk limit exceeded: maximum 0"}},
		{"empty catalog", input{[]FlatOption{WithMaxChunks(0)}, nil},
			expected{results: []SearchResult{}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			trace := &chunkTrace{mockEmbedder: newMockEmbedder(map[string][]float32{
				"query": {1, 0, 0}, "deposit": {1, 0, 0},
			})}
			index := NewFlatIndex(trace, trace, tc.input.options...)
			err := index.Swap(t.Context(), tc.input.docs)
			if tc.expected.err == "" {
				require.NoError(t, err)
			} else {
				assert.ErrorIs(t, err, ErrChunkLimitExceeded)
				assert.EqualError(t, err, tc.expected.err)
			}
			assert.ElementsMatch(t, tc.expected.documents, trace.documents)
			assert.ElementsMatch(t, tc.expected.batches, trace.batches)
			assert.Equal(t, tc.expected.seen, trace.seen)
			assert.Equal(t, tc.expected.count, index.ChunkCount())
			got, err := index.Search(t.Context(), "query", 0)
			require.NoError(t, err)
			assert.Equal(t, tc.expected.results, got)
		})
	}
}

func TestFlatIndexNegativeChunkLimit(t *testing.T) {
	assert.PanicsWithValue(t, "search: max chunks must be non-negative", func() {
		NewFlatIndex(&singleChunkAdapter{}, newMockEmbedder(nil), WithMaxChunks(-1))
	})
}

func TestFlatIndexChunkLimitFailedBuild(t *testing.T) {
	type input struct {
		docs map[string]string
	}
	type mocks struct {
		adapterErr error
		cancelLast bool
	}
	type expected struct {
		batches [][]string
		err     string
		cause   error
	}
	type testCase struct {
		name     string
		input    input
		mocks    mocks
		expected expected
	}
	unreadable := errors.New("unreadable document")
	tests := []testCase{
		{"adapter error", input{map[string]string{"new": "a"}}, mocks{adapterErr: unreadable},
			expected{nil, "search: chunk adapter failed for new: unreadable document", unreadable}},
		{"canceled at the last chunk", input{map[string]string{"a": "a", "b": "b"}},
			mocks{cancelLast: true}, expected{nil, "context canceled", context.Canceled}},
		{"invalid embedding", input{map[string]string{"new": "a|bad"}}, mocks{},
			expected{[][]string{{"a", "bad"}},
				"search: embedding shape invalid for new: chunk 1 has dimension 1, want 3", nil}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			trace := &chunkTrace{mockEmbedder: newMockEmbedder(map[string][]float32{"bad": {1}})}
			index := NewFlatIndex(trace, trace, WithMaxChunks(2))
			require.NoError(t, index.Add(ctx, map[string]string{"old": "original"}))
			trace.documents, trace.batches = nil, nil
			trace.onChunk = func() error {
				if tc.mocks.cancelLast && len(trace.documents) == len(tc.input.docs) {
					cancel()
				}
				return tc.mocks.adapterErr
			}
			err := index.Swap(ctx, tc.input.docs)
			assert.EqualError(t, err, tc.expected.err)
			if tc.expected.cause != nil {
				assert.ErrorIs(t, err, tc.expected.cause)
			}
			assert.Equal(t, tc.expected.batches, trace.batches)
			assert.Equal(t, 1, index.ChunkCount())
			got, err := index.Search(t.Context(), "query", 0)
			require.NoError(t, err)
			assert.Equal(t, []SearchResult{{Id: "old", Snippet: "original"}}, got)
		})
	}
}

func TestFusedIndexChunkLimitBeforeAnySourceChanges(t *testing.T) {
	trace := &chunkTrace{mockEmbedder: newMockEmbedder(nil)}
	flat := NewFlatIndex(trace, trace, WithMaxChunks(2))
	second := NewFlatIndex(&singleChunkAdapter{}, trace, WithMaxChunks(3))
	unlimited := NewFlatIndex(&singleChunkAdapter{}, trace)
	keyword := &mockSearchIndex{}
	fused := NewFusedIndex(&WeightedLinearFuser{}, map[string]SearchIndex[string]{
		"vector": flat, "second": second, "unlimited": unlimited, "keyword": keyword,
	}, nil)
	ctx := t.Context()
	require.NoError(t, fused.Swap(ctx, map[string]string{"old": "first|second"}))
	assert.Equal(t, []string{"first|second"}, trace.documents)
	assert.ElementsMatch(t, [][]string{{"first", "second"}, {"first|second"}, {"first|second"}},
		trace.batches)
	trace.batches = nil
	trace.documents = nil

	err := fused.Swap(ctx, map[string]string{"rent": "price|deposit", "tour": "visit"})
	assert.ErrorIs(t, err, ErrChunkLimitExceeded)
	assert.EqualError(t, err, "search: swap on vector failed: search: chunk limit exceeded: maximum 2")
	assert.ElementsMatch(t, []string{"price|deposit", "visit"}, trace.documents)
	assert.Empty(t, trace.batches)
	assert.Equal(t, 1, keyword.swapCalls)
	assert.Equal(t, 2, flat.ChunkCount())
	assert.Equal(t, 1, second.ChunkCount())
	assert.Equal(t, 1, unlimited.ChunkCount())
	got, err := flat.Search(ctx, "query", 0)
	require.NoError(t, err)
	assert.Equal(t, []SearchResult{{Id: "old", Snippet: "first"}}, got)

	require.NoError(t, fused.Swap(ctx, map[string]string{"tour": "visit"}))
	assert.Equal(t, 1, flat.ChunkCount())
	assert.Equal(t, 2, keyword.swapCalls)
}

func TestFlatIndexChunkLimitOnReplacement(t *testing.T) {
	type input struct {
		id  string
		doc string
	}
	type expected struct {
		count   int
		batches [][]string
		results []SearchResult
		err     error
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	other := SearchResult{Id: "tour", Snippet: "visit"}
	original := []SearchResult{{Id: "rent", Snippet: "price"}, other}
	tests := []testCase{
		{"new document", input{"food", "lunch"}, expected{3, nil, original, ErrChunkLimitExceeded}},
		{"grow", input{"rent", "a|b|c"}, expected{3, nil, original, ErrChunkLimitExceeded}},
		{"replace", input{"rent", "a|b"}, expected{3, [][]string{{"a", "b"}},
			[]SearchResult{{Id: "rent", Snippet: "a"}, other}, nil}},
		{"shrink", input{"rent", "a"}, expected{2, [][]string{{"a"}},
			[]SearchResult{{Id: "rent", Snippet: "a"}, other}, nil}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			trace := &chunkTrace{mockEmbedder: newMockEmbedder(nil)}
			index := NewFlatIndex(trace, trace, WithMaxChunks(3))
			require.NoError(t, index.Swap(ctx, map[string]string{
				"rent": "price|deposit", "tour": "visit",
			}))
			trace.batches = nil
			err := index.Add(ctx, map[string]string{tc.input.id: tc.input.doc})
			assert.ErrorIs(t, err, tc.expected.err)
			assert.Equal(t, tc.expected.batches, trace.batches)
			assert.Equal(t, tc.expected.count, index.ChunkCount())
			results, err := index.Search(ctx, "query", 0)
			require.NoError(t, err)
			assert.Equal(t, tc.expected.results, results)

			require.NoError(t, index.Remove("rent"))
			assert.Equal(t, 1, index.ChunkCount())
			require.NoError(t, index.Add(ctx, map[string]string{"food": "lunch|dinner"}))
			assert.Equal(t, 3, index.ChunkCount())
			require.NoError(t, index.Swap(ctx, nil))
			assert.Equal(t, 0, index.ChunkCount())
		})
	}
}

// This adapter reuses both the slice and the offset after each document.
type scratchChunks struct {
	offset int
	buffer [1]Chunk
}

func (a *scratchChunks) Chunks(doc string, _ TokenCounter, _ int) ([]Chunk, error) {
	if doc == "" {
		return nil, nil
	}
	a.offset = len(doc) - 1
	a.buffer[0] = Chunk{Text: doc, Snippet: doc[a.offset:], SnippetOffset: &a.offset}
	return a.buffer[:], nil
}

func TestFlatIndexChunkLimitDetachesInputs(t *testing.T) {
	trace := &chunkTrace{mockEmbedder: newMockEmbedder(map[string][]float32{
		"123": {1, 0, 0}, "query": {1, 0, 0},
	})}
	index := NewFlatIndex(&scratchChunks{}, trace, WithMaxChunks(2))
	ctx := t.Context()
	require.NoError(t, index.Swap(ctx, map[string]string{"a": "A", "b": "123", "empty": ""}))
	assert.Equal(t, 2, index.ChunkCount())
	assert.ElementsMatch(t, [][]string{{"A"}, {"123"}}, trace.batches)
	got, err := index.Search(ctx, "query", 0)
	require.NoError(t, err)
	assert.Equal(t, []SearchResult{
		{Id: "b", Score: 1, Snippet: "3", SnippetLocation: &SnippetLocation{Start: 2}},
		{Id: "a", Snippet: "A", SnippetLocation: &SnippetLocation{Start: 0}},
	}, got)
	require.NoError(t, index.Add(ctx, map[string]string{"b": ""}))
	assert.Equal(t, 1, index.ChunkCount())
	assert.ElementsMatch(t, [][]string{{"A"}, {"123"}}, trace.batches)
}

func TestFlatIndexChunkLimitConcurrentWriters(t *testing.T) {
	embedder := &heldIndexEmbedder{
		mockEmbedder: newMockEmbedder(nil),
		entered:      make(chan struct{}, 1),
		release:      make(chan struct{}),
	}
	release := sync.OnceFunc(func() { close(embedder.release) })
	defer release()
	ctx := t.Context()
	index := NewFlatIndex(&singleChunkAdapter{}, embedder, WithMaxChunks(1))
	done := make(chan error, 1)
	go func() { done <- index.Add(ctx, map[string]string{"one": "held document"}) }()
	select {
	case <-embedder.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("Add did not reach the embedder")
	}
	assert.Equal(t, 0, index.ChunkCount())
	got, err := index.Search(ctx, "query", 0)
	require.NoError(t, err)
	assert.Equal(t, []SearchResult{}, got)

	// An Add cannot spend the same slot. A Swap cannot replace the catalog under
	// the pending Add. Both must honor cancellation while they wait.
	waitCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	blocked := make(chan error, 2)
	go func() { blocked <- index.Add(waitCtx, map[string]string{"two": "other"}) }()
	go func() { blocked <- index.Swap(waitCtx, map[string]string{"two": "other"}) }()
	for range 2 {
		select {
		case err := <-blocked:
			assert.ErrorIs(t, err, context.DeadlineExceeded)
		case <-time.After(2 * time.Second):
			t.Fatal("update did not observe the deadline")
		}
	}
	release()
	require.NoError(t, <-done)
	assert.ErrorIs(t, index.Add(ctx, map[string]string{"two": "other"}), ErrChunkLimitExceeded)
	assert.Equal(t, 1, index.ChunkCount())
	got, err = index.Search(ctx, "query", 0)
	require.NoError(t, err)
	assert.Equal(t, []SearchResult{{Id: "one", Snippet: "held document"}}, got)
}
