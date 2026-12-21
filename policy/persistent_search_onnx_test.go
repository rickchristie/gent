//go:build cgo

package policy

import (
	"os"
	"testing"

	"github.com/rickchristie/gent/search"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Exercise the same policy fields that can change independently in a service.
// Use actual ONNX passage vectors and compare the entire answer after each restart.
func TestPolicyRestartWithLocalModel(t *testing.T) {
	if os.Getenv("GENT_SKIP_ONNX") != "" {
		t.Skip("GENT_SKIP_ONNX set")
	}
	model := testEmbedder(t)
	defer func() { assert.NoError(t, model.Close()) }()
	dir := t.TempDir()
	ctx := t.Context()
	type input struct {
		keyword, body, intent string
	}
	type expected struct {
		words, flat search.IndexingStats
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	const question = "When is rent due?"
	const first = "Bayar sewa setiap hari Selasa."
	const second = "Bayar sewa setiap hari Jumat."
	const edited = "Can I pay on Friday?"
	reuseWords := search.IndexingStats{TotalDocuments: 1, ReusedDocuments: 1}
	indexWords := search.IndexingStats{TotalDocuments: 1, ProcessedDocuments: 1}
	vectors := func(processed, newCount int) search.IndexingStats {
		return search.IndexingStats{
			TotalDocuments: 1, ReusedDocuments: 1 - processed, ProcessedDocuments: processed,
			TotalChunks: 2, ReusedEmbeddings: 2 - newCount, ComputedEmbeddings: newCount,
		}
	}
	tests := []testCase{
		{"cold", input{"pay", first, question}, expected{indexWords, vectors(1, 2)}},
		{"keyword only", input{"rent", first, question}, expected{indexWords, vectors(0, 0)}},
		{"intent only", input{"rent", first, edited}, expected{reuseWords, vectors(1, 1)}},
		{"body only", input{"rent", second, edited}, expected{indexWords, vectors(1, 1)}},
		{"unchanged", input{"rent", second, edited}, expected{reuseWords, vectors(0, 0)}},
	}
	p := openPolicyCatalog(t, model, dir, false)
	defer func() { p.close(t) }()
	for _, tc := range tests {
		docs := map[string]*Policy{"payments": {
			Id: "payments", Keywords: []string{tc.input.keyword},
			FullContent: tc.input.body, SyntheticQueries: []string{tc.input.intent},
		}}
		require.NoError(t, p.both.Sync(ctx, docs), tc.name)
		assert.Equal(t, tc.expected, expected{p.words.IndexingStats(), p.flat.IndexingStats()},
			tc.name)
		want := p.results(t, "rent sewa", 5)
		require.Len(t, want[2], 1)
		p.close(t)
		p = openPolicyCatalog(t, model, dir, false)
		ready, err := p.both.Load(ctx)
		require.NoError(t, err, tc.name)
		require.True(t, ready, tc.name)
		assert.Equal(t, expected{reuseWords, vectors(0, 0)},
			expected{p.words.IndexingStats(), p.flat.IndexingStats()})
		assert.Equal(t, want, p.results(t, "rent sewa", 5), tc.name)
	}
}
