package policy

import (
	"context"
	"testing"
	"unicode/utf8"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/search"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mockTokenCounter approximates ~4 chars per token for unit testing.
type mockTokenCounter struct{}

func (m *mockTokenCounter) TokenCount(s string) int { return len(s) / 4 }

// ============================================================================
// PolicyBleveAdapter tests
// ============================================================================

func TestPolicyBleveAdapter_Convert(t *testing.T) {
	adapter := &PolicyBleveAdapter{}
	p := &Policy{
		Id:          "cancellation-refund",
		FullContent: "Customers may cancel within 24 hours.",
		Keywords:    []string{"cancel", "refund"},
	}

	result, err := adapter.Convert(p)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{
		"id":          "cancellation-refund",
		"keywords":    "cancel refund",
		"fullcontent": "Customers may cancel within 24 hours.",
	}, result)
}

func TestPolicyBleveAdapter_Query(t *testing.T) {
	adapter := &PolicyBleveAdapter{}
	q, err := adapter.Query("cancellation refund")
	require.NoError(t, err)
	assert.NotNil(t, q)
}

// ============================================================================
// PolicyChunkAdapter tests
// ============================================================================

func TestPolicyChunkAdapter_Chunks(t *testing.T) {
	adapter := &PolicyChunkAdapter{}
	p := &Policy{
		Id: "cancellation-refund",
		FullContent: `## Cancellation Terms

Customers may cancel within 24 hours for a full refund.`,
		Keywords:         []string{"cancel", "refund"},
		SyntheticQueries: []string{"customer wants to cancel", "how to get a refund"},
	}

	chunks, err := adapter.Chunks(p, &mockTokenCounter{}, 512)
	require.NoError(t, err)
	require.Len(t, chunks, 3, "heading chunk + content chunk + synthetic queries chunk")

	zeroOffset := 0
	// First chunk: the policy ID heading alone (MarkdownChunker emits headings as sections).
	assert.Equal(t, search.Chunk{
		Text:          "# cancellation-refund",
		Metadata:      nil,
		SnippetOffset: &zeroOffset,
	}, chunks[0])

	// The generated ancestor is in the embedding text. The snippet starts at the source heading.
	contentOffset := len("# cancellation-refund\n\n")
	assert.Equal(t, search.Chunk{
		Text: `h1: cancellation-refund
## Cancellation Terms

Customers may cancel within 24 hours for a full refund.`,
		Snippet:       p.FullContent,
		SnippetOffset: &contentOffset,
		Metadata:      map[string]string{"h1": "cancellation-refund"},
	}, chunks[1])

	// Third chunk: synthetic queries with policy ID heading.
	// Snippet is set to the first content chunk so search results show policy
	// content, not the synthetic query text.
	assert.Equal(t, search.Chunk{
		Text: `# cancellation-refund

customer wants to cancel
how to get a refund`,
		Snippet:  chunks[0].Text,
		Metadata: map[string]string{"h1": "cancellation-refund", "type": "synthetic_queries"},
	}, chunks[2])
}

func TestPolicyChunkAdapter_NoSyntheticQueries(t *testing.T) {
	adapter := &PolicyChunkAdapter{}
	p := &Policy{
		Id:          "simple-policy",
		FullContent: "A simple policy with no synthetic queries.",
	}

	chunks, err := adapter.Chunks(p, &mockTokenCounter{}, 512)
	require.NoError(t, err)
	assert.Len(t, chunks, 1, "no synthetic queries → only content chunk")
}

func TestPolicyEmbeddingCapacity(t *testing.T) {
	tc := search.TokenCounterFunc(utf8.RuneCountInString)
	p := &Policy{
		Id: "x", FullContent: "一二三四五六七八九", SyntheticQueries: []string{"abcdef"},
	}
	adapter := &PolicyChunkAdapter{}
	chunks, err := adapter.Chunks(p, tc, 8)
	require.NoError(t, err)
	query := func(text string) search.Chunk {
		return search.Chunk{
			Text: text, Snippet: "# x",
			Metadata: map[string]string{"h1": "x", "type": "synthetic_queries"},
		}
	}
	heading, start, tail := 0, 5, 29
	assert.Equal(t, []search.Chunk{
		{Text: "# x", SnippetOffset: &heading},
		{Text: "一二三四五六七八", SnippetOffset: &start},
		{Text: "九", SnippetOffset: &tail},
		query(`# x

abc`),
		query(`# x

def`),
	}, chunks)
	chunks, err = adapter.Chunks(p, tc, 5)
	assert.Nil(t, chunks)
	assert.ErrorIs(t, err, search.ErrInputTooLong)
	assert.EqualError(t, err, "search: embedding input exceeds model capacity: "+
		"cannot fit source at byte 0 with required context in 5 tokens")
}

// ============================================================================
// PolicySearchTool.Call formatting tests
// ============================================================================

// mockPolicyIndex is a mock SearchIndex for testing Call formatting.
type mockPolicyIndex struct {
	results []search.SearchResult
}

func (m *mockPolicyIndex) Search(
	_ context.Context, _ string, _ int,
) ([]search.SearchResult, error) {
	return m.results, nil
}

func (m *mockPolicyIndex) Add(_ context.Context, _ map[string]*Policy) error { return nil }
func (m *mockPolicyIndex) Remove(_ ...string) error                          { return nil }
func (m *mockPolicyIndex) Swap(_ context.Context, _ map[string]*Policy) error {
	return nil
}

func TestSuggestPoliciesKeepsFusedTieOrder(t *testing.T) {
	// The chunk merge must keep the fuser's order even for one chunk.
	tool := &PolicySearchTool{
		index: &mockPolicyIndex{results: []search.SearchResult{
			{Id: "refund", Score: 1}, {Id: "cancel", Score: 0.5}, {Id: "change", Score: 0.5},
		}},
		policies: map[string]*Policy{
			"refund": {Id: "refund", Description: "Refunds"},
			"cancel": {Id: "cancel", Description: "Cancellations"},
			"change": {Id: "change", Description: "Changes"},
		},
	}
	want := []PolicySuggestion{
		{Id: "refund", Description: "Refunds"},
		{Id: "cancel", Description: "Cancellations"},
		{Id: "change", Description: "Changes"},
	}
	for range 32 {
		got, err := tool.SuggestPolicies(t.Context(), "Refund options", 3)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
}

func TestPolicySearchTool_Call_NoResults(t *testing.T) {
	tool := &PolicySearchTool{
		name:     "search_policy",
		index:    &mockPolicyIndex{results: nil},
		policies: map[string]*Policy{},
		topK:     3,
	}

	result, err := tool.Call(
		context.Background(), &gent.BasicLoopData{}, PolicySearchInput{Query: "nonexistent"},
	)
	require.NoError(t, err)
	assert.Equal(t,
		"No policies found matching your query. Try different keywords or a broader search.",
		gent.ContentTextData(result.Parts))
}

func TestPolicySearchTool_Call_SingleResult(t *testing.T) {
	tool := &PolicySearchTool{
		name:  "search_policy",
		index: &mockPolicyIndex{results: []search.SearchResult{{Id: "cancel-policy", Score: 0.9}}},
		policies: map[string]*Policy{
			"cancel-policy": {
				Id: "cancel-policy",
				FullContent: `## Cancellation

Customers may cancel within 24 hours.`,
			},
		},
		topK: 3,
	}

	result, err := tool.Call(
		context.Background(), &gent.BasicLoopData{}, PolicySearchInput{Query: "cancel"},
	)
	require.NoError(t, err)
	assert.Equal(t, `# cancel-policy

## Cancellation

Customers may cancel within 24 hours.`, gent.ContentTextData(result.Parts))
}

func TestPolicySearchTool_Call_MultipleResults(t *testing.T) {
	tool := &PolicySearchTool{
		name: "search_policy",
		index: &mockPolicyIndex{results: []search.SearchResult{
			{Id: "cancel-policy", Score: 0.9},
			{Id: "refund-policy", Score: 0.7},
		}},
		policies: map[string]*Policy{
			"cancel-policy": {Id: "cancel-policy", FullContent: "Cancel within 24 hours."},
			"refund-policy": {Id: "refund-policy", FullContent: "Refund in 5-7 days."},
		},
		topK: 3,
	}

	result, err := tool.Call(
		context.Background(), &gent.BasicLoopData{}, PolicySearchInput{Query: "cancel refund"},
	)
	require.NoError(t, err)
	assert.Equal(t, `# cancel-policy

Cancel within 24 hours.

---

# refund-policy

Refund in 5-7 days.`, gent.ContentTextData(result.Parts))
}

func TestPolicySearchTool_Call_EmptyQuery(t *testing.T) {
	tool := &PolicySearchTool{
		name:     "search_policy",
		index:    &mockPolicyIndex{},
		policies: map[string]*Policy{},
		topK:     3,
	}

	response, err := tool.Call(
		context.Background(), &gent.BasicLoopData{}, PolicySearchInput{Query: ""},
	)
	assert.NoError(t, err)
	assert.Equal(t, &gent.ToolExecutionResponse{Status: gent.ToolInvalidArguments,
		Instructions: "query must contain at least one character."}, response)
}

// ============================================================================
// PolicySearchTool metadata tests
// ============================================================================

func TestPolicySearchTool_ToolInterface(t *testing.T) {
	tool := &PolicySearchTool{
		name:             "search_airline_policy",
		description:      "Search airline policies",
		keywords:         []string{"policy"},
		syntheticQueries: []string{"find policy"},
	}

	assert.Equal(t, "search_airline_policy", tool.Name())
	assert.Equal(t, "Search airline policies", tool.Description())
	assert.Equal(t, "", tool.Policy())
	assert.NotNil(t, tool.ParameterSchema())
}

func TestPolicySearchTool_IndexableToolInterface(t *testing.T) {
	tool := &PolicySearchTool{
		keywords:         []string{"policy", "guidance"},
		syntheticQueries: []string{"find policy", "search rules"},
	}

	assert.Equal(t, "Policy & Guidance", tool.Domain())
	assert.Equal(t, []string{"lookup", "policy"}, tool.Categories())
	assert.Equal(t, []string{"policy", "guidance"}, tool.Keywords())
	assert.Equal(t, []string{"find policy", "search rules"}, tool.SyntheticQueries())
}

// ============================================================================
// PolicySearchTool snippet-only mode tests
// ============================================================================

func TestPolicySearchTool_Call_SnippetOnly_SingleResult(t *testing.T) {
	tool := &PolicySearchTool{
		name:       "search_policy",
		resultMode: SearchResultSnippet,
		index: &mockPolicyIndex{results: []search.SearchResult{
			{Id: "cancel-policy", Score: 0.9, Snippet: "Cancel within 24 hours"},
		}},
		policies: map[string]*Policy{
			"cancel-policy": {
				Id:          "cancel-policy",
				FullContent: "Full cancellation policy content here.",
			},
		},
		topK: 3,
	}

	result, err := tool.Call(
		context.Background(), &gent.BasicLoopData{}, PolicySearchInput{Query: "cancel"},
	)
	require.NoError(t, err)
	assert.Equal(t, `id: cancel-policy
Cancel within 24 hours`, gent.ContentTextData(result.Parts))
}

func TestPolicySearchTool_Call_SnippetOnly_MultipleResults(t *testing.T) {
	tool := &PolicySearchTool{
		name:       "search_policy",
		resultMode: SearchResultSnippet,
		index: &mockPolicyIndex{results: []search.SearchResult{
			{Id: "cancel-policy", Score: 0.9, Snippet: "Cancel within 24 hours"},
			{Id: "refund-policy", Score: 0.7, Snippet: "Refund in 5-7 days"},
		}},
		policies: map[string]*Policy{
			"cancel-policy": {
				Id:          "cancel-policy",
				FullContent: "Full cancellation content.",
			},
			"refund-policy": {
				Id:          "refund-policy",
				FullContent: "Full refund content.",
			},
		},
		topK: 3,
	}

	result, err := tool.Call(
		context.Background(), &gent.BasicLoopData{}, PolicySearchInput{Query: "cancel refund"},
	)
	require.NoError(t, err)
	assert.Equal(t, `id: cancel-policy
Cancel within 24 hours

---

id: refund-policy
Refund in 5-7 days`, gent.ContentTextData(result.Parts))
}

func TestPolicySearchTool_Call_FullContent_StillWorks(t *testing.T) {
	// Verify that snippetOnly=false (default) still returns full content.
	tool := &PolicySearchTool{
		name:       "search_policy",
		resultMode: SearchResultFull,
		index: &mockPolicyIndex{results: []search.SearchResult{
			{Id: "cancel-policy", Score: 0.9, Snippet: "Cancel within 24 hours"},
		}},
		policies: map[string]*Policy{
			"cancel-policy": {
				Id:          "cancel-policy",
				FullContent: "Full cancellation policy content here.",
			},
		},
		topK: 3,
	}

	result, err := tool.Call(
		context.Background(), &gent.BasicLoopData{}, PolicySearchInput{Query: "cancel"},
	)
	require.NoError(t, err)
	assert.Equal(t, `# cancel-policy

Full cancellation policy content here.`, gent.ContentTextData(result.Parts))
}

func TestPolicySearchTool_Call_TitleOnly_SingleResult(t *testing.T) {
	tool := &PolicySearchTool{
		name:       "search_policy",
		resultMode: SearchResultTitle,
		index: &mockPolicyIndex{results: []search.SearchResult{
			{Id: "cancel-policy", Score: 0.9, Snippet: "ignored"},
		}},
		policies: map[string]*Policy{
			"cancel-policy": {
				Id:          "cancel-policy",
				Description: "Cancellation terms and refund rules",
				FullContent: "Full content ignored.",
			},
		},
		topK: 3,
	}

	result, err := tool.Call(
		context.Background(), &gent.BasicLoopData{}, PolicySearchInput{Query: "cancel"},
	)
	require.NoError(t, err)
	assert.Equal(t, `id: cancel-policy
description: Cancellation terms and refund rules`, gent.ContentTextData(result.Parts))
}

func TestPolicySearchTool_Call_TitleOnly_MultipleResults(t *testing.T) {
	tool := &PolicySearchTool{
		name:       "search_policy",
		resultMode: SearchResultTitle,
		index: &mockPolicyIndex{results: []search.SearchResult{
			{Id: "cancel-policy", Score: 0.9},
			{Id: "refund-policy", Score: 0.7},
		}},
		policies: map[string]*Policy{
			"cancel-policy": {
				Id:          "cancel-policy",
				Description: "Cancellation terms",
				FullContent: "ignored",
			},
			"refund-policy": {
				Id:          "refund-policy",
				Description: "Refund processing timeline",
				FullContent: "ignored",
			},
		},
		topK: 3,
	}

	result, err := tool.Call(
		context.Background(),
		&gent.BasicLoopData{}, PolicySearchInput{Query: "cancel refund"},
	)
	require.NoError(t, err)
	assert.Equal(t, `id: cancel-policy
description: Cancellation terms

---

id: refund-policy
description: Refund processing timeline`, gent.ContentTextData(result.Parts))
}

// ============================================================================
// GetPolicyTool tests
// ============================================================================

func TestGetPolicyTool_Call_Found(t *testing.T) {
	tool := &GetPolicyTool{
		name: "get_policy",
		policies: map[string]*Policy{
			"cancel-policy": {
				Id:          "cancel-policy",
				FullContent: "Full cancellation policy content.",
			},
		},
	}

	result, err := tool.Call(
		context.Background(), &gent.BasicLoopData{}, GetPolicyInput{PolicyID: "cancel-policy"},
	)
	require.NoError(t, err)
	assert.Equal(t, `# cancel-policy

Full cancellation policy content.`, gent.ContentTextData(result.Parts))
}

func TestGetPolicyTool_Call_NotFound(t *testing.T) {
	tool := &GetPolicyTool{
		name:     "get_policy",
		policies: map[string]*Policy{},
	}

	result, err := tool.Call(
		context.Background(),
		&gent.BasicLoopData{}, GetPolicyInput{PolicyID: "nonexistent"},
	)
	assert.NoError(t, err)
	assert.Equal(t, &gent.ToolExecutionResponse{Status: gent.ToolExecuted,
		Instructions: `Policy "nonexistent" was not found. Search for an available policy.`}, result)
}

func TestGetPolicyTool_Call_EmptyID(t *testing.T) {
	tool := &GetPolicyTool{
		name:     "get_policy",
		policies: map[string]*Policy{},
	}

	response, err := tool.Call(
		context.Background(), &gent.BasicLoopData{}, GetPolicyInput{PolicyID: ""},
	)
	assert.NoError(t, err)
	assert.Equal(t, &gent.ToolExecutionResponse{Status: gent.ToolInvalidArguments,
		Instructions: "policy_id must contain at least one character."}, response)
}

func TestGetPolicyTool_ToolInterface(t *testing.T) {
	tool := NewGetPolicyTool([]*Policy{
		{Id: "test", FullContent: "content"},
	})

	assert.Equal(t, "get_policy", tool.Name())
	assert.NotEmpty(t, tool.Description())
	assert.Equal(t, "", tool.Policy())
	assert.NotNil(t, tool.ParameterSchema())
}

func TestGetPolicyTool_IndexableToolInterface(t *testing.T) {
	tool := NewGetPolicyTool([]*Policy{})

	assert.Equal(t, "Policy & Guidance", tool.Domain())
	assert.Equal(t, []string{"lookup", "policy"}, tool.Categories())
	assert.NotEmpty(t, tool.Keywords())
	assert.NotEmpty(t, tool.SyntheticQueries())
}

func TestGetPolicyTool_WithName(t *testing.T) {
	tool := NewGetPolicyTool([]*Policy{}).
		WithName("get_airline_policy").
		WithDescription("Get airline policy by ID")

	assert.Equal(t, "get_airline_policy", tool.Name())
	assert.Equal(t, "Get airline policy by ID", tool.Description())
}

func TestPolicyChunkAdapterFingerprint(t *testing.T) {
	type input struct {
		policy Policy
	}
	type expected struct {
		reusable bool
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	doc := Policy{Id: "rent", FullContent: "terms", SyntheticQueries: []string{"price", "fee"}}
	tests := []testCase{
		{"display and keyword edits", input{Policy{Id: "rent", FullContent: "terms",
			Description: "new", Keywords: []string{"rent"}, SyntheticQueries: []string{"price", "fee"}}},
			expected{true}},
		{"field boundary", input{Policy{Id: "ren", FullContent: "tterms",
			SyntheticQueries: doc.SyntheticQueries}}, expected{}},
		{"new content", input{Policy{Id: "rent", FullContent: "updated",
			SyntheticQueries: doc.SyntheticQueries}}, expected{}},
		{"query order", input{Policy{Id: "rent", FullContent: "terms",
			SyntheticQueries: []string{"fee", "price"}}}, expected{}},
		{"query boundary", input{Policy{Id: "rent", FullContent: "terms",
			SyntheticQueries: []string{"pricef", "ee"}}}, expected{}},
	}
	adapter := &PolicyChunkAdapter{}
	start := adapter.Fingerprint(&doc)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected.reusable, start == adapter.Fingerprint(&tc.input.policy))
		})
	}
}

func TestPolicyLexicalFingerprint(t *testing.T) {
	type input struct{ doc Policy }
	type expected struct{ same bool }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	doc := Policy{Id: "rent", FullContent: "terms", Keywords: []string{"cost", "fee"}}
	tests := []testCase{
		{"same", input{doc}, expected{true}},
		{"other source", input{Policy{Id: "rent", FullContent: "terms", Keywords: doc.Keywords,
			Description: "long", SyntheticQueries: []string{"price"}}}, expected{true}},
		{"boundary", input{Policy{Id: "ren", FullContent: "tterms", Keywords: doc.Keywords}}, expected{}},
		{"new content", input{Policy{Id: "rent", FullContent: "new", Keywords: doc.Keywords}},
			expected{}},
		{"new keywords", input{Policy{Id: "rent", FullContent: "terms",
			Keywords: []string{"cos", "tfee"}}}, expected{}},
	}
	adapter := &PolicyBleveAdapter{}
	first := adapter.Fingerprint(&doc)
	for _, tc := range tests {
		assert.Equal(t, tc.expected.same, adapter.Fingerprint(&tc.input.doc) == first, tc.name)
	}
}
