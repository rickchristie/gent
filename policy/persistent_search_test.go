package policy

import (
	"context"
	"crypto/sha256"
	"math/rand"
	"reflect"
	"strconv"
	"testing"

	"github.com/rickchristie/gent/search"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Use the real policy adapters and ranking path with a byte budget in portable builds.
// Distinct, repeatable vectors make an incorrect association visible in the full score.
type catalogEmbedder struct{}

func (catalogEmbedder) Close() error            { return nil }
func (catalogEmbedder) Dimensions() int         { return 3 }
func (catalogEmbedder) MaxTokens() int          { return 128 }
func (catalogEmbedder) TokenCount(s string) int { return len(s) }

func (catalogEmbedder) EmbedText(_ context.Context, text string) ([]float32, error) {
	h := sha256.Sum256([]byte(text))
	return []float32{float32(h[0]) / 512, float32(h[1]) / 512, float32(h[2]) / 512}, nil
}

func (e catalogEmbedder) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	return e.EmbedText(ctx, text)
}

func (e catalogEmbedder) EmbedTextBatch(ctx context.Context, texts []string) ([][]float32, error) {
	vectors := make([][]float32, len(texts))
	for i, text := range texts {
		vector, err := e.EmbedText(ctx, text)
		if err != nil {
			return nil, err
		}
		vectors[i] = vector
	}
	return vectors, nil
}

type policyCatalog struct {
	words *search.BleveIndex[*Policy]
	flat  *search.FlatIndex[*Policy]
	both  *search.FusedIndex[*Policy]
	cache *search.FlatIndexCache
}

// Read while both the matching body and the document frequencies change.
// A valid search sees either the earlier catalog or the next one in full.
func TestPolicyReadDuringRefresh(t *testing.T) {
	ctx := t.Context()
	model := catalogEmbedder{}
	p := openPolicyCatalog(t, model, t.TempDir(), true)
	defer p.close(t)
	a := map[string]*Policy{"payments": {Id: "payments", FullContent: "Pay rent monthly."}}
	b := map[string]*Policy{
		"payments": {Id: "payments", FullContent: "New rent schedule."},
		"terms":    {Id: "terms", FullContent: "Written terms."},
	}
	require.NoError(t, p.both.Sync(ctx, b))
	after := p.results(t, "rent", 10)
	require.NoError(t, p.both.Sync(ctx, a))
	before := p.results(t, "rent", 10)
	require.NotEqual(t, before, after)
	start := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		<-start
		for range 25 {
			for _, docs := range []map[string]*Policy{b, a} {
				if err := p.both.Sync(ctx, docs); err != nil {
					done <- err
					return
				}
			}
		}
		done <- nil
	}()
	close(start)
	defer func() { assert.NoError(t, <-done) }()
	for range 100 {
		// Each call has its own read boundary. The three calls need not
		// observe the same generation as one another.
		for i, hits := range p.results(t, "rent", 10) {
			if !reflect.DeepEqual(before[i], hits) {
				require.Equal(t, after[i], hits, "source %d", i)
			}
		}
	}
}

func openPolicyCatalog(
	t *testing.T, model search.Embedder, dir string, snippets bool,
) *policyCatalog {
	t.Helper()
	var p policyCatalog
	var err error
	lex := []search.BleveOption{search.WithBleveSnippetText(snippets)}
	vec := []search.FlatOption{search.WithFlatSnippetText(snippets)}
	if dir != "" {
		lex = append(lex, search.WithBlevePersistentCache(search.BleveCacheConfig{
			Path: dir, IndexVersion: "policy-1",
		}))
		p.cache, err = search.OpenFlatIndexCache(search.FlatIndexCacheConfig{
			Path: dir, ChunkingVersion: "body-and-queries", EmbeddingVersion: "local-1",
		})
		require.NoError(t, err)
		vec = append(vec, search.WithPersistentCache(p.cache))
	}
	p.words, err = search.NewBleveIndex(&PolicyBleveAdapter{}, lex...)
	require.NoError(t, err)
	p.flat = search.NewFlatIndex(&PolicyChunkAdapter{}, model, vec...)
	p.both = search.NewFusedIndex(&search.WeightedLinearFuser{
		Weights:          map[string]float64{"bm25": 0.4, "semantic": 0.6},
		NormalizeSources: map[string]bool{"bm25": true},
	}, map[string]search.SearchIndex[*Policy]{"bm25": p.words, "semantic": p.flat}, nil)
	return &p
}

func (p *policyCatalog) close(t *testing.T) {
	t.Helper()
	assert.NoError(t, p.words.Close())
	if p.cache != nil {
		assert.NoError(t, p.cache.Close())
	}
}

// Compare both individual sources too. A winning semantic snippet can otherwise
// conceal a stale keyword or a different highlight in the lexical index.
func (p *policyCatalog) results(t *testing.T, query string, limit int) [][]search.SearchResult {
	t.Helper()
	var all [][]search.SearchResult
	for _, index := range []search.SearchIndex[*Policy]{p.words, p.flat, p.both} {
		hits, err := index.Search(t.Context(), query, limit)
		require.NoError(t, err)
		all = append(all, hits)
	}
	return all
}

// After each change compare with an independent, uncached bulk rebuild. Include
// deliberate ties, overlapping keywords, old IDs, multibyte text and synthetic queries.
func TestPolicySyncMatchesRebuild(t *testing.T) {
	type input struct {
		snippets bool
		query    string
		limit    int
	}
	type expected struct {
		restored bool
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	tests := []testCase{
		{"highlights", input{true, "pay deposit rent 2", 28}, expected{true}},
		{"locations only", input{false, "pay deposit rent 2", 28}, expected{true}},
		{"cutoff", input{false, "deposit", 3}, expected{true}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, dir := t.Context(), t.TempDir()
			model := catalogEmbedder{}
			active := openPolicyCatalog(t, model, dir, tc.input.snippets)
			defer func() { active.close(t) }()
			docs := make(map[string]*Policy)
			require.NoError(t, active.both.Sync(ctx, docs))
			// Use a fixed sequence so each failing edit can be reproduced by step.
			rng := rand.New(rand.NewSource(221))
			for step := range 64 {
				id := "policy-" + strconv.Itoa(rng.Intn(21))
				n := strconv.Itoa(rng.Intn(6))
				doc := &Policy{
					Id: id, FullContent: "Café — when to pay rent deposit " + n + ".",
					Keywords:         []string{"deposit", n, "rent"},
					SyntheticQueries: []string{"How to pay? " + n},
				}
				second := "policy-" + strconv.Itoa((step+1)%21)
				if second == id {
					second = "policy-" + strconv.Itoa(step%21)
				}
				switch rng.Intn(8) {
				case 0:
					delete(docs, id)
					delete(docs, second)
					require.NoError(t, active.both.Remove(id, second, id))
				case 1:
					delete(docs, id)
					require.NoError(t, active.both.Remove(id))
				case 2:
					docs[id] = doc
					require.NoError(t, active.both.Sync(ctx, docs))
				case 3:
					require.NoError(t, active.both.Sync(ctx, docs))
				case 4:
					docs[id] = doc
					require.NoError(t, active.both.Swap(ctx, docs))
				case 5, 6:
					other := &Policy{Id: second, FullContent: "Pay deposit " + n}
					docs[id], docs[second] = doc, other
					require.NoError(t, active.both.Add(ctx, map[string]*Policy{
						id: doc, second: other,
					}))
				default:
					docs[id] = doc
					require.NoError(t, active.both.Add(ctx, map[string]*Policy{id: doc}))
				}
				fresh := openPolicyCatalog(t, model, "", tc.input.snippets)
				require.NoError(t, fresh.both.Swap(ctx, docs))
				want := fresh.results(t, tc.input.query, tc.input.limit)
				fresh.close(t)
				check := func() {
					t.Helper()
					got := active.results(t, tc.input.query, tc.input.limit)
					require.Equal(t, want, got, "step %d, ID %s", step, id)
				}
				check()
				if step%4 == 0 {
					active.close(t)
					active = openPolicyCatalog(t, model, dir, tc.input.snippets)
					ready, err := active.both.Load(ctx)
					require.NoError(t, err)
					require.Equal(t, tc.expected.restored, ready)
					check()
				}
			}
		})
	}
}
