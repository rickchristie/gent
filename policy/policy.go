// Package policy provides a reusable PolicySearchTool backed by hybrid BM25 + semantic search.
//
// Users define policies as [Policy] structs with Markdown content, then create a
// [PolicySearchTool] that agents can call to discover relevant policies by natural language
// queries. The tool uses [search.FusedIndex] with 40% BM25 + 60% semantic search for
// high-quality policy retrieval.
//
// # Usage
//
//	policies := []*policy.Policy{
//	    {
//	        Id:          "cancellation-refund",
//	        FullContent: "## Cancellation Policy\n\nCustomers may cancel...",
//	        Keywords:    []string{"cancel", "refund"},
//	        SyntheticQueries: []string{"customer wants to cancel"},
//	    },
//	}
//	tool, err := policy.NewPolicySearchTool(ctx, embedder, policies)
//	tc.RegisterTool(tool)
//
// # Policy Design Guidelines
//
// Each Policy should be short and atomic — one topic per struct. Long monolithic policies
// get chunked during indexing, and information buried in the middle of long chunks suffers
// from the "lost in the middle" problem where embedding models and LLMs attend less strongly
// to content far from chunk boundaries.
//
// Recommended: 150-300 words per policy in Markdown format. Use headings for structure. If a
// topic needs more than 300 words, split it into multiple policies.
//
// FullContent must be Markdown. The [search.MarkdownChunker] uses headings as section
// boundaries and prepends heading ancestors for context when chunking. Policies without
// Markdown headings still work but get less structured chunking.
//
// # Table Preprocessing
//
// If your policies contain tables, convert them to natural language sentences before
// setting FullContent. See [search.MarkdownChunker] documentation for details.
package policy

import (
	"crypto/sha256"
	"fmt"
	"strings"

	"github.com/blevesearch/bleve/v2"
	"github.com/blevesearch/bleve/v2/mapping"
	"github.com/blevesearch/bleve/v2/search/query"
	"github.com/rickchristie/gent/search"
)

// Policy represents a searchable policy document. Each policy should cover one topic
// (atomic policies). See package documentation for design guidelines.
type Policy struct {
	// Id is a human-readable unique identifier for the policy. Use lowercase with hyphens
	// (e.g., "cancellation-refund", "baggage-allowance"). This is used as a search key
	// (exact match gets highest BM25 boost) and displayed in search results.
	Id string

	// Description is a short one-line summary of what the policy covers. Displayed in
	// search results when using SearchResultTitle mode. Not indexed for search — purely
	// for display.
	Description string

	// FullContent is the policy text in Markdown format. Keep it short and atomic — one topic
	// per policy, 150-300 words recommended. Use headings for structure. The MarkdownChunker
	// will split long content at heading boundaries with ancestor context.
	FullContent string

	// Keywords are BM25 search terms that help keyword-based search find this policy. Include
	// synonyms and abbreviations the agent might use. Example: for a cancellation policy,
	// include "cancel", "refund", "credit", "cancellation".
	Keywords []string

	// SyntheticQueries are natural language phrases that should match this policy in semantic
	// search. These represent how an agent or user would describe the need for this policy.
	// Example: "customer wants to cancel their booking", "how to process a refund".
	SyntheticQueries []string
}

// PolicyBleveAdapter implements [search.BleveAdapter] for [*Policy]. It indexes policies
// with field-specific boosting optimized for policy search:
//   - id: keyword (exact match, boost 10.0) — searching by policy ID gets highest priority
//   - keywords: text (analyzed, boost 3.0) — domain-specific search terms
//   - fullcontent: text (analyzed, boost 1.0) — full-text search over policy body
type PolicyBleveAdapter struct{}

func (a *PolicyBleveAdapter) Mapping() mapping.IndexMapping {
	keyword := bleve.NewKeywordFieldMapping()
	text := bleve.NewTextFieldMapping()
	text.Analyzer = "standard"
	text.Store = true

	docMapping := bleve.NewDocumentMapping()
	docMapping.AddFieldMappingsAt("id", keyword)
	docMapping.AddFieldMappingsAt("keywords", text)
	docMapping.AddFieldMappingsAt("fullcontent", text)

	indexMapping := bleve.NewIndexMapping()
	indexMapping.DefaultMapping = docMapping
	return indexMapping
}

// Fingerprint covers only lexical fields. Synthetic queries affect vector chunks alone.
func (*PolicyBleveAdapter) Fingerprint(p *Policy) [sha256.Size]byte {
	h := sha256.New()
	fmt.Fprintf(h, "%d:%s%d:%s", len(p.Id), p.Id, len(p.FullContent), p.FullContent)
	for _, keyword := range p.Keywords {
		fmt.Fprintf(h, "%d:%s", len(keyword), keyword)
	}
	return [sha256.Size]byte(h.Sum(nil))
}

func (a *PolicyBleveAdapter) Convert(p *Policy) (any, error) {
	return map[string]string{
		"id":          p.Id,
		"keywords":    strings.Join(p.Keywords, " "),
		"fullcontent": p.FullContent,
	}, nil
}

func (a *PolicyBleveAdapter) IDFFields() (string, []search.IDFField) {
	return "standard", []search.IDFField{
		{Field: "keywords", Boost: 3.0},
		{Field: "fullcontent", Boost: 1.0},
	}
}

func (a *PolicyBleveAdapter) Query(queryText string) (query.Query, error) {
	idMatch := bleve.NewMatchQuery(queryText)
	idMatch.SetField("id")
	idMatch.SetBoost(10.0)

	keywordsMatch := bleve.NewMatchQuery(queryText)
	keywordsMatch.SetField("keywords")
	keywordsMatch.SetBoost(3.0)

	contentMatch := bleve.NewMatchQuery(queryText)
	contentMatch.SetField("fullcontent")
	contentMatch.SetBoost(1.0)

	disj := bleve.NewDisjunctionQuery(idMatch, keywordsMatch, contentMatch)
	disj.SetMin(1)
	return disj, nil
}

// PolicyChunkAdapter implements [search.ChunkAdapter] for [*Policy]. It converts policies
// into chunks for semantic embedding:
//  1. Primary content: prepends "# {Id}" heading to FullContent, then uses MarkdownChunker
//  2. Synthetic queries: creates extra chunks from SyntheticQueries joined by newline,
//     enabling semantic search to match intent-phrased queries
type PolicyChunkAdapter struct{}

// Fingerprint covers the fields used by Chunks. Lengths keep adjacent fields and
// synthetic queries distinct even when the content includes separators.
func (a *PolicyChunkAdapter) Fingerprint(p *Policy) [sha256.Size]byte {
	h := sha256.New()
	fmt.Fprintf(h, "%d:%s%d:%s", len(p.Id), p.Id, len(p.FullContent), p.FullContent)
	for _, query := range p.SyntheticQueries {
		fmt.Fprintf(h, "%d:%s", len(query), query)
	}
	return [sha256.Size]byte(h.Sum(nil))
}

func (a *PolicyChunkAdapter) Chunks(
	p *Policy, tc search.TokenCounter, maxTokens int,
) ([]search.Chunk, error) {

	// Primary content with policy ID as heading.
	primary := fmt.Sprintf("# %s\n\n%s", p.Id, p.FullContent)
	chunker := &search.MarkdownChunker{MaxTokens: maxTokens}
	chunks, err := chunker.ChunkForEmbedding(primary, "", tc)
	if err != nil || len(p.SyntheticQueries) == 0 {
		return chunks, err
	}

	// Keep the policy ID with every intent-phrased query. A query has no source location.
	// Show the first policy passage when a query matches.
	queries, err := chunker.ChunkForEmbedding(
		strings.Join(p.SyntheticQueries, "\n"), "# "+p.Id+"\n\n", tc,
	)
	if err != nil {
		return nil, err
	}
	for i := range queries {
		queries[i].Snippet = chunks[0].Text
		queries[i].SnippetOffset = nil
		queries[i].Metadata = map[string]string{"h1": p.Id, "type": "synthetic_queries"}
	}
	return append(chunks, queries...), nil
}
