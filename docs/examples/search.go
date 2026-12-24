package examples

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/common"
	"github.com/rickchristie/gent/policy"
	"github.com/rickchristie/gent/search"
	"github.com/rickchristie/gent/toolchain"
)

func keywordSearch(ctx context.Context) (results []search.SearchResult, err error) {
	// docs:start search-keywords
	index, err := search.NewBleveIndex(&policy.PolicyBleveAdapter{})
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, index.Close()) }()
	if err := index.Add(ctx, map[string]*policy.Policy{
		"refund": {Id: "refund", FullContent: "Refunds are available within 30 days."},
	}); err != nil {
		return nil, err
	}
	return index.Search(ctx, "refund", 3)
	// docs:end search-keywords
}

func vectorSearch(ctx context.Context, embedder search.Embedder) ([]search.SearchResult, error) {
	// docs:start search-vector
	index := search.NewFlatIndex(&policy.PolicyChunkAdapter{}, embedder)
	if err := index.Add(ctx, map[string]*policy.Policy{
		"refund": {Id: "refund", FullContent: "Refunds are available within 30 days."},
	}); err != nil {
		return nil, err
	}
	return index.Search(ctx, "refund", 3)
	// The caller owns the shared embedder and closes it after all users finish.
	// docs:end search-vector
}

// docs:start search-adapter
type Article struct {
	Body string
}

type ArticleChunks struct{}

func (ArticleChunks) Chunks(
	article Article, counter search.TokenCounter, maxTokens int,
) ([]search.Chunk, error) {
	chunker := search.MarkdownChunker{MaxTokens: maxTokens}
	return chunker.ChunkForEmbedding(article.Body, "", counter)
}

// docs:end search-adapter

// docs:start search-fingerprint
func (ArticleChunks) Fingerprint(article Article) [32]byte {
	return sha256.Sum256([]byte(article.Body))
}

// docs:end search-fingerprint

func articleSearch(ctx context.Context, embedder search.Embedder) ([]search.SearchResult, error) {
	// docs:start search-article
	index := search.NewFlatIndex(ArticleChunks{}, embedder)
	if err := index.Add(ctx, map[string]Article{
		"refund": {Body: "Refunds are available within 30 days."},
	}); err != nil {
		return nil, err
	}
	return index.Search(ctx, "refund", 3)
	// docs:end search-article
}

func fusedSearch(
	first, second search.SearchIndex[*policy.Policy],
) *search.FusedIndex[*policy.Policy] {
	// docs:start search-fused
	fuser := &search.WeightedLinearFuser{
		Weights:          map[string]float64{"keyword": 0.4, "vector": 0.6},
		NormalizeSources: map[string]bool{"keyword": true},
	}
	index := search.NewFusedIndex(fuser,
		map[string]search.SearchIndex[*policy.Policy]{"keyword": first, "vector": second},
		map[string]int{"keyword": 10, "vector": 10},
	)
	// docs:end search-fused
	return index
}

func policyLocations(
	ctx context.Context, embedder search.Embedder, policies map[string]*policy.Policy, query string,
) (hits []search.SearchResult, err error) {
	// docs:start search-locations
	keyword, err := search.NewBleveIndex(
		&policy.PolicyBleveAdapter{}, search.WithBleveSnippetText(false),
	)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, keyword.Close()) }()
	vector := search.NewFlatIndex(
		&policy.PolicyChunkAdapter{}, embedder, search.WithFlatSnippetText(false),
	)
	index := fusedSearch(keyword, vector)
	// docs:end search-locations
	if err := index.Swap(ctx, policies); err != nil {
		return nil, err
	}
	return index.Search(ctx, query, 3)
}

var errInvalidCatalog = errors.New("invalid catalog")

func buildPolicyCatalog(
	ctx context.Context, keyword search.SearchIndex[*policy.Policy], embedder search.Embedder,
	policies map[string]*policy.Policy, maxChunks int,
) (*search.FusedIndex[*policy.Policy], int, error) {
	// docs:start search-chunk-limit
	vector := search.NewFlatIndex(
		&policy.PolicyChunkAdapter{}, embedder, search.WithMaxChunks(maxChunks),
	)
	index := fusedSearch(keyword, vector)
	if err := index.Swap(ctx, policies); err != nil {
		if errors.Is(err, search.ErrChunkLimitExceeded) {
			return nil, 0, fmt.Errorf("%w: %w", errInvalidCatalog, err)
		}
		return nil, 0, err
	}
	return index, vector.ChunkCount(), nil
	// docs:end search-chunk-limit
}

func openPolicyCache(path, embeddingVersion string) (*search.FlatIndexCache, error) {
	// docs:start search-cache-open
	return search.OpenFlatIndexCache(search.FlatIndexCacheConfig{
		Path:             path,
		ChunkingVersion:  "policy-v1",
		EmbeddingVersion: embeddingVersion,
	})
	// docs:end search-cache-open
}

func openPolicyWords(path string) (*search.BleveIndex[*policy.Policy], error) {
	// docs:start search-cache-words
	return search.NewBleveIndex(&policy.PolicyBleveAdapter{},
		search.WithBlevePersistentCache(search.BleveCacheConfig{
			Path: path, IndexVersion: "policy-v1",
		}),
	)
	// docs:end search-cache-words
}

// readAll returns a complete snapshot. Callers decide when a previously saved
// catalog is fresh enough to serve before the next reconciliation.
func restorePolicies(ctx context.Context, index *search.FusedIndex[*policy.Policy],
	readAll func(context.Context) (map[string]*policy.Policy, error),
) error {
	// docs:start search-cache-load
	loaded, err := index.Load(ctx)
	if err != nil {
		return fmt.Errorf("load policy indexes: %w", err)
	}
	if loaded {
		return nil
	}
	docs, err := readAll(ctx)
	if err != nil {
		return err
	}
	return index.Sync(ctx, docs)
	// docs:end search-cache-load
}

func policyChanges(ctx context.Context, index *search.FusedIndex[*policy.Policy],
	changed map[string]*policy.Policy, removed []string) error {
	// docs:start search-cache-events
	if err := index.Add(ctx, changed); err != nil {
		return err
	}
	return index.Remove(removed...)
	// docs:end search-cache-events
}

func persistentPolicyCatalog(
	ctx context.Context, keyword search.SearchIndex[*policy.Policy], embedder search.Embedder,
	cache *search.FlatIndexCache, policies map[string]*policy.Policy,
) (*search.FusedIndex[*policy.Policy], search.IndexingStats, error) {
	// docs:start search-cache-sync
	vector := search.NewFlatIndex(
		&policy.PolicyChunkAdapter{}, embedder,
		search.WithPersistentCache(cache),
		search.WithMaxChunks(25000),
	)
	index := fusedSearch(keyword, vector)
	if err := index.Sync(ctx, policies); err != nil {
		return nil, search.IndexingStats{}, err
	}
	return index, vector.IndexingStats(), nil
	// docs:end search-cache-sync
}

func policyTools(ctx context.Context, embedder search.Embedder) (gent.ToolChain, error) {
	// docs:start policies-register
	policies := []*policy.Policy{{
		Id:          "refund",
		FullContent: "Refunds are available within 30 days.",
		Keywords:    []string{"refund", "return"},
	}}
	find, err := policy.NewPolicySearchTool(ctx, embedder, policies)
	if err != nil {
		return nil, err
	}
	find.WithResultMode(policy.SearchResultSnippet).WithTopK(3)
	chain := toolchain.New()
	chain.RegisterTool(find)
	chain.RegisterTool(policy.NewGetPolicyTool(policies))
	// Search returns guidance. The application still enforces its action rules.
	// docs:end policies-register
	return chain, nil
}

func localEmbedder(config common.ModelConfig, modelPath, tokenizerPath string) (
	search.Embedder, error,
) {
	// docs:start embedder-create
	embedder, err := search.NewOnnxEmbedder(config, search.OnnxOptions{
		ModelPath:      modelPath,
		TokenizerPath:  tokenizerPath,
		NumThreads:     2,
		MaxConcurrency: 2,
	})
	if err != nil {
		return nil, err
	}
	// Close the embedder after all index and query work has stopped.
	// docs:end embedder-create
	return embedder, nil
}

func embedText(ctx context.Context, embedder search.Embedder) ([][]float32, error) {
	// docs:start embedder-use
	vectors, err := embedder.EmbedTextBatch(ctx, []string{"A refund policy.", "A delivery policy."})
	if err != nil {
		return nil, err
	}
	// EmbedQuery applies the query-side preparation for the selected model.
	query, err := embedder.EmbedQuery(ctx, "refund")
	if err != nil {
		return nil, err
	}
	// docs:end embedder-use
	return append(vectors, query), nil
}
