package examples

import (
	"context"
	"crypto/sha256"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/common"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/format"
	"github.com/rickchristie/gent/output"
	"github.com/rickchristie/gent/policy"
	"github.com/rickchristie/gent/search"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Constant vectors make the index behavior independent of remote models and model downloads.
type fixtureEmbedder struct{}

func (fixtureEmbedder) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	return []float32{1, 0}, ctx.Err()
}
func (fixtureEmbedder) EmbedText(ctx context.Context, text string) ([]float32, error) {
	return []float32{1, 0}, ctx.Err()
}
func (fixtureEmbedder) EmbedTextBatch(ctx context.Context, texts []string) ([][]float32, error) {
	values := make([][]float32, len(texts))
	for i := range texts {
		values[i] = []float32{1, 0}
	}
	return values, ctx.Err()
}
func (fixtureEmbedder) MaxTokens() int             { return 128 }
func (fixtureEmbedder) Dimensions() int            { return 2 }
func (fixtureEmbedder) TokenCount(text string) int { return len(strings.Fields(text)) }
func (fixtureEmbedder) Close() error               { return nil }

func TestCachedPolicyCatalog(t *testing.T) {
	type input struct {
		content string
	}
	type expected struct {
		stats   search.IndexingStats
		snippet string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	first := search.IndexingStats{
		TotalDocuments: 1, ProcessedDocuments: 1, TotalChunks: 2, ComputedEmbeddings: 2,
	}
	restart := search.IndexingStats{
		TotalDocuments: 1, ReusedDocuments: 1, TotalChunks: 2, ReusedEmbeddings: 2,
	}
	edit := search.IndexingStats{
		TotalDocuments: 1, ProcessedDocuments: 1, TotalChunks: 2,
		ComputedEmbeddings: 1, ReusedEmbeddings: 1,
	}
	original := `# tour

Open from noon.`
	updated := `# tour

Open from ten.`
	tests := []testCase{
		{"first build", input{"Open from noon."}, expected{first, original}},
		{"restart", input{"Open from noon."}, expected{restart, original}},
		{"same query and new snippet", input{"Open from ten."}, expected{edit, updated}},
	}
	path := t.TempDir()
	for _, tc := range tests {
		t.Log(tc.name)
		cache, err := openPolicyCache(path, "constant-v1")
		require.NoError(t, err)
		keyword, err := openPolicyWords(filepath.Join(path, "words"))
		require.NoError(t, err)
		docs := map[string]*policy.Policy{
			"tour": {Id: "tour", FullContent: tc.input.content,
				SyntheticQueries: []string{"Can I visit?"}},
		}
		index, stats, err := persistentPolicyCatalog(t.Context(), keyword, fixtureEmbedder{}, cache, docs)
		require.NoError(t, err)
		assert.Equal(t, tc.expected.stats, stats)
		require.NoError(t, cache.Close())
		got, err := index.Search(t.Context(), "appointment", 1)
		require.NoError(t, err)
		assert.Equal(t, []search.SearchResult{{
			Id: "tour", Score: 0.6, Snippet: tc.expected.snippet,
			SnippetLocation: &search.SnippetLocation{Start: 0},
			Metadata: map[string]any{
				"vector_raw": 1.0, "vector_normalized": 1.0, "vector_weighted": 0.6,
			},
		}}, got)
		require.NoError(t, keyword.Close())
	}
}

func TestRestorePolicies(t *testing.T) {
	ctx := t.Context()
	path := t.TempDir()
	initial := map[string]*policy.Policy{
		"tour": {Id: "tour", FullContent: "Open from noon."},
		"keys": {Id: "keys", FullContent: "Collect at the desk."},
		"fee":  {Id: "fee", FullContent: "The fee is ten."},
	}
	changed := map[string]*policy.Policy{
		"fee":  {Id: "fee", FullContent: "The fee is five."},
		"mail": {Id: "mail", FullContent: "Collect at reception."},
	}
	calls := 0
	readAll := func(context.Context) (map[string]*policy.Policy, error) {
		calls++
		return initial, nil
	}
	open := func() (*search.FusedIndex[*policy.Policy], func()) {
		cache, err := openPolicyCache(filepath.Join(path, "vectors"), "constant-v1")
		require.NoError(t, err)
		words, err := openPolicyWords(filepath.Join(path, "words"))
		require.NoError(t, err)
		flat := search.NewFlatIndex(&policy.PolicyChunkAdapter{}, fixtureEmbedder{},
			search.WithPersistentCache(cache))
		return fusedSearch(words, flat), func() {
			require.NoError(t, words.Close())
			require.NoError(t, cache.Close())
		}
	}
	index, closeIndex := open()
	require.NoError(t, restorePolicies(ctx, index, readAll))
	require.NoError(t, policyChanges(ctx, index, changed, []string{"tour", "keys"}))
	before, err := index.Search(ctx, "appointment", 5)
	require.NoError(t, err)
	require.Len(t, before, 2)
	assert.ElementsMatch(t, []string{"fee", "mail"}, []string{before[0].Id, before[1].Id})
	closeIndex()
	index, closeIndex = open()
	defer closeIndex()
	require.NoError(t, restorePolicies(ctx, index, readAll))
	assert.Equal(t, 1, calls)
	after, err := index.Search(ctx, "appointment", 5)
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

func TestArticleFingerprint(t *testing.T) {
	doc := Article{Body: "Refunds are available."}
	assert.Equal(t, sha256.Sum256([]byte(doc.Body)), ArticleChunks{}.Fingerprint(doc))
}

func TestPolicyCatalogChunkLimit(t *testing.T) {
	type input struct {
		maxChunks int
	}
	type expected struct {
		count int
		hits  []search.SearchResult
		err   string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	hits := []search.SearchResult{
		{Id: "rent", Score: 0.6, Snippet: `# rent

Rent is due on the first day.`, SnippetLocation: &search.SnippetLocation{Start: 0},
			Metadata: map[string]any{
				"vector_raw": 1.0, "vector_normalized": 1.0, "vector_weighted": 0.6,
			}},
		{Id: "tour", Score: 0.6, Snippet: `# tour

Tours start at noon.`, SnippetLocation: &search.SnippetLocation{Start: 0},
			Metadata: map[string]any{
				"vector_raw": 1.0, "vector_normalized": 1.0, "vector_weighted": 0.6,
			}},
	}
	tests := []testCase{
		{"synthetic queries count", input{2}, expected{
			err: "invalid catalog: search: swap on vector failed: search: chunk limit exceeded: maximum 2",
		}},
		{"exact fit", input{3}, expected{count: 3, hits: hits}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			keyword, err := search.NewBleveIndex(&policy.PolicyBleveAdapter{})
			if !assert.NoError(t, err) {
				return
			}
			t.Cleanup(func() { assert.NoError(t, keyword.Close()) })
			policies := map[string]*policy.Policy{
				"rent": {Id: "rent", FullContent: "Rent is due on the first day."},
				"tour": {Id: "tour", FullContent: "Tours start at noon.",
					SyntheticQueries: []string{"When can I visit?"}},
			}
			index, count, err := buildPolicyCatalog(
				ctx, keyword, fixtureEmbedder{}, policies, tc.input.maxChunks,
			)
			assert.Equal(t, tc.expected.count, count)
			if tc.expected.err != "" {
				assert.Nil(t, index)
				assert.ErrorIs(t, err, errInvalidCatalog)
				assert.ErrorIs(t, err, search.ErrChunkLimitExceeded)
				assert.EqualError(t, err, tc.expected.err)
				return
			}
			if !assert.NoError(t, err) {
				return
			}
			got, err := index.Search(ctx, "appointment", 0)
			assert.NoError(t, err)
			assert.Equal(t, tc.expected.hits, got)
		})
	}
}

func TestPolicyLocations(t *testing.T) {
	policies := map[string]*policy.Policy{
		"tour": {Id: "tour", FullContent: "Tours start at noon."},
	}
	hits, err := policyLocations(t.Context(), fixtureEmbedder{}, policies, "appointment")
	require.NoError(t, err)
	assert.Equal(t, []search.SearchResult{{
		Id: "tour", Score: 0.6, SnippetLocation: &search.SnippetLocation{Start: 0},
		Metadata: map[string]any{
			"vector_raw": 1.0, "vector_normalized": 1.0, "vector_weighted": 0.6,
		},
	}}, hits)
}

func TestSearchExamples(t *testing.T) {
	ctx := context.Background()
	embedder := fixtureEmbedder{}
	keyword, err := keywordSearch(ctx)
	assert.NoError(t, err)
	// This is Bleve's fixed score and highlighted ID for this one-document fixture.
	assert.Equal(t, []search.SearchResult{{Id: "refund", Score: 0.07122961654954943,
		Snippet:         "<mark>refund</mark>",
		SnippetLocation: &search.SnippetLocation{Field: "id", Start: 0}}}, keyword)
	vector, err := vectorSearch(ctx, embedder)
	assert.NoError(t, err)
	assert.Equal(t, []search.SearchResult{{Id: "refund", Score: 1,
		Snippet: `# refund

Refunds are available within 30 days.`,
		SnippetLocation: &search.SnippetLocation{Start: 0}}}, vector)
	articles, err := articleSearch(ctx, embedder)
	assert.NoError(t, err)
	assert.Equal(t, []search.SearchResult{{Id: "refund", Score: 1,
		Snippet:         "Refunds are available within 30 days.",
		SnippetLocation: &search.SnippetLocation{Start: 0}}}, articles)
	first := search.NewFlatIndex(&policy.PolicyChunkAdapter{}, embedder)
	second := search.NewFlatIndex(&policy.PolicyChunkAdapter{}, embedder)
	index := fusedSearch(first, second)
	assert.NoError(t, replaceDocuments(ctx, index))
	fused, err := index.Search(ctx, "refund", 3)
	assert.NoError(t, err)
	assert.Equal(t, []search.SearchResult{{Id: "refund", Score: 1,
		Snippet: `# refund

Refunds are available within 14 days.`,
		SnippetLocation: &search.SnippetLocation{Start: 0},
		Metadata: map[string]any{
			"keyword_raw": float64(1), "keyword_normalized": float64(1),
			"keyword_weighted": 0.4, "vector_raw": float64(1), "vector_weighted": 0.6,
			"vector_normalized": float64(1),
		}}}, fused)
	assert.NoError(t, index.Remove("refund"))
	empty, err := index.Search(ctx, "refund", 3)
	assert.NoError(t, err)
	assert.Empty(t, empty)
	vectors, err := embedText(ctx, embedder)
	assert.NoError(t, err)
	assert.Equal(t, [][]float32{{1, 0}, {1, 0}, {1, 0}}, vectors)

	chain, err := policyTools(ctx, embedder)
	assert.NoError(t, err)
	model := &scriptModel{Calls: []*gent.ModelToolCallRequest{
		toolCall("get_policy", `{"policy_id":"refund"}`),
	}, Answer: "Refunds are available within 30 days."}
	// docs:start policies-runner
	loop := react.NewLoop(gent.DefaultModelId, output.NewTextOutput())
	runner := executor.NewRunner(loop, &gent.Config{
		Runtime:   gent.NewRuntime(gent.ModelRegistry{gent.DefaultModelId: model}),
		ToolChain: chain})
	// Keep the embedder open until all conversations that use these tools have finished.
	// docs:end policies-runner
	answer, _ := runText(t, runner)
	assert.Equal(t, "Refunds are available within 30 days.", answer)
	assert.Len(t, model.Requests, 2)
	runCheck(t, &gent.Config{ToolChain: chain}, func(execCtx *gent.ExecutionContext) error {
		plan, err := chain.PrepareCalls(execCtx, []*gent.ModelToolCallRequest{
			toolCall("get_policy", `{"policy_id":"refund"}`)})
		if err != nil {
			return err
		}
		record, err := chain.ExecuteNext(execCtx, plan, format.NewXML())
		if err != nil {
			return err
		}
		assert.Equal(t, gent.ToolExecuted, record.Execution().Status)
		assert.Equal(t, `# refund

Refunds are available within 30 days.`,
			gent.ContentTextData(record.Execution().Parts))
		return nil
	})
}

func TestLocalEmbeddingExample(t *testing.T) {
	directory := t.TempDir()
	tokenizer := filepath.Join(directory, "tokenizer.json")
	assert.NoError(t, os.WriteFile(tokenizer, []byte(`{
  "version": "1.0",
  "model": {"type": "WordLevel", "vocab": {"[UNK]": 0, "x": 1}, "unk_token": "[UNK]"},
  "pre_tokenizer": {"type": "Whitespace"}
}`), 0600))
	config := common.ModelConfig{Model: common.ModelInfo{MaxTokenChunks: 16}, Dimensions: 2,
		Pooling: common.PoolingMean, InputNames: []string{"input_ids"},
		OutputName: "last_hidden_state"}
	embedder, err := localEmbedder(config, "../../search/testdata/quantized_matmul.onnx", tokenizer)
	if errors.Is(err, search.ErrOnnxUnavailable) {
		assert.Nil(t, embedder)
		t.Log("The native runtime is unavailable; verified the explicit unavailable result.")
		return
	}
	if !assert.NoError(t, err) {
		return
	}
	defer func() { assert.NoError(t, embedder.Close()) }()
	vector, err := embedder.EmbedText(context.Background(), "x")
	assert.NoError(t, err)
	norm := float32(math.Sqrt(64770*64770 + 32640*32640))
	assert.Equal(t, []float32{64770 / norm, 32640 / norm}, vector)
}
