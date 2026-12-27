package policy

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/schema"
	"github.com/rickchristie/gent/search"
)

// PolicySearchInput is the input to the PolicySearchTool.
type PolicySearchInput struct {
	Query string `json:"query"`
}

// PolicySearchTool is a tool that searches policies using hybrid BM25 + semantic search.
// It implements [gent.Tool] with string output (not JSON-wrapped) so that policy content
// renders as Markdown in the agent's observation, not as escaped JSON.
//
// # Fusion Weights (40% BM25, 60% Semantic)
//
// Policy search uses a 40/60 BM25/semantic split (vs 30/70 for tool search) because policies
// have higher keyword overlap with natural language queries — policy titles and content use
// formal, findable terms like "cancellation", "refund", "baggage". BM25 contributes more
// signal for policies than for tool search where vocabulary mismatch is more severe.
//
// # Search Flow
//
//  1. Agent calls search_policy with a natural language query
//  2. FusedIndex fans out to BM25 (Bleve) and semantic (FlatIndex via ONNX embedder)
//  3. BM25 scores are normalized against theoretical max; semantic scores pass through
//  4. Weighted linear combination produces fused ranking
//  5. Top-N matching policies are returned as Markdown text (not JSON)
//
// # Usage
//
//	tool, err := policy.NewPolicySearchTool(ctx, embedder, policies)
//	tc.RegisterTool(tool)
//
// SearchResultMode controls what PolicySearchTool returns for each match.
type SearchResultMode string

const (
	// SearchResultFull returns the full policy content (default).
	SearchResultFull SearchResultMode = ""
	// SearchResultSnippet returns policy ID + search snippet.
	SearchResultSnippet SearchResultMode = "snippet"
	// SearchResultTitle returns only the policy ID.
	SearchResultTitle SearchResultMode = "title"
)

type PolicySearchTool struct {
	name        string
	description string
	index       search.SearchIndex[*Policy]
	policies    map[string]*Policy
	topK        int
	resultMode  SearchResultMode

	// IndexableTool metadata for SearchChain compatibility.
	keywords         []string
	syntheticQueries []string
}

// GetPolicyInput is the input to the GetPolicyTool.
type GetPolicyInput struct {
	PolicyID string `json:"policy_id"`
}

// GetPolicyTool retrieves a single policy by its exact ID. Use this after
// PolicySearchTool returns snippets to fetch the full content of a specific policy.
type GetPolicyTool struct {
	name             string
	description      string
	policies         map[string]*Policy
	keywords         []string
	syntheticQueries []string
}

// NewPolicySearchTool creates a PolicySearchTool backed by FusedIndex with 40% BM25 + 60%
// semantic search. The embedder must be initialized. All policies are indexed immediately.
func NewPolicySearchTool(
	ctx context.Context, embedder search.Embedder, policies []*Policy,
) (*PolicySearchTool, error) {
	bleveIdx, err := search.NewBleveIndex(&PolicyBleveAdapter{})
	if err != nil {
		return nil, fmt.Errorf("policy: failed to create BleveIndex: %w", err)
	}

	flatIdx := search.NewFlatIndex(&PolicyChunkAdapter{}, embedder)

	fuser := &search.WeightedLinearFuser{
		Weights:          map[string]float64{"bm25": 0.4, "semantic": 0.6},
		NormalizeSources: map[string]bool{"bm25": true, "semantic": false},
	}

	fusedIdx := search.NewFusedIndex(fuser,
		map[string]search.SearchIndex[*Policy]{"bm25": bleveIdx, "semantic": flatIdx},
		map[string]int{"bm25": 20, "semantic": 20},
	)

	docs := make(map[string]*Policy, len(policies))
	policyMap := make(map[string]*Policy, len(policies))
	for _, p := range policies {
		docs[p.Id] = p
		policyMap[p.Id] = p
	}

	if err := fusedIdx.Swap(ctx, docs); err != nil {
		err = errors.Join(err, bleveIdx.Close())
		return nil, fmt.Errorf("policy: failed to index policies: %w", err)
	}

	return &PolicySearchTool{
		name:        "search_policy",
		description: "Search policy by describing what you need",
		index:       fusedIdx,
		policies:    policyMap,
		topK:        3,
		keywords: []string{
			"policy", "procedure", "guideline", "rules", "terms", "SOP",
		},
		syntheticQueries: []string{
			"find company policy", "search guidance procedures",
			"look up rules for this situation",
		},
	}, nil
}

// NewGetPolicyTool creates a GetPolicyTool that can retrieve policies by ID.
// Pass the same policies slice used for PolicySearchTool so both tools share
// the same data.
func NewGetPolicyTool(policies []*Policy) *GetPolicyTool {
	policyMap := make(map[string]*Policy, len(policies))
	for _, p := range policies {
		policyMap[p.Id] = p
	}
	return &GetPolicyTool{
		name:        "get_policy",
		description: "Get full policy content by ID",
		policies:    policyMap,
		keywords: []string{
			"policy", "get", "read", "retrieve", "full content",
		},
		syntheticQueries: []string{
			"get policy by ID",
			"read the full policy content",
			"retrieve specific policy details",
		},
	}
}

// WithName sets the tool name. Default: "search_policy".
func (t *PolicySearchTool) WithName(name string) *PolicySearchTool {
	t.name = name
	return t
}

// WithDescription sets the tool description.
func (t *PolicySearchTool) WithDescription(desc string) *PolicySearchTool {
	t.description = desc
	return t
}

// WithTopK sets the maximum number of policies to return. Default: 3.
func (t *PolicySearchTool) WithTopK(topK int) *PolicySearchTool {
	t.topK = topK
	return t
}

// WithResultMode sets what each search result contains. Default: [SearchResultFull].
// Use [SearchResultSnippet] for ID + snippet, or [SearchResultTitle] for ID only.
// When not using full mode, the agent should use [GetPolicyTool] to read full content.
func (t *PolicySearchTool) WithResultMode(
	mode SearchResultMode,
) *PolicySearchTool {
	t.resultMode = mode
	return t
}

// WithIndexableKeywords sets the keywords for IndexableTool (SearchChain compatibility).
func (t *PolicySearchTool) WithIndexableKeywords(kw []string) *PolicySearchTool {
	t.keywords = kw
	return t
}

// WithIndexableSyntheticQueries sets synthetic queries for IndexableTool.
func (t *PolicySearchTool) WithIndexableSyntheticQueries(sq []string) *PolicySearchTool {
	t.syntheticQueries = sq
	return t
}

// --- gent.Tool[PolicySearchInput] implementation ---

func (t *PolicySearchTool) Name() string        { return t.name }
func (t *PolicySearchTool) Description() string { return t.description }
func (t *PolicySearchTool) Policy() string      { return "" }

func (t *PolicySearchTool) Strict() bool                 { return false }
func (t *PolicySearchTool) OutputSchema() map[string]any { return map[string]any{"type": "string"} }

// Recover returns control to the model because the earlier read was not saved.
func (t *PolicySearchTool) Recover(context.Context, *gent.ToolRecoveryRequest[PolicySearchInput]) (
	*gent.ToolRecoveryResponse, error,
) {
	return &gent.ToolRecoveryResponse{Status: gent.ToolRecoveryUnresolved,
		Instructions: "The earlier policy read was not saved. Request current policy data if needed.",
	}, nil
}

func (t *PolicySearchTool) UnrecoverableErrorInstructions() string { return "" }

func (t *PolicySearchTool) ParameterSchema() map[string]any {
	return schema.Object(map[string]*schema.Property{
		"query": schema.String(
			"Natural language description of what policy you need. " +
				"Examples: 'cancellation refund rules', 'baggage allowance by class'",
		).MinLength(1),
	}, "query")
}

func (t *PolicySearchTool) Call(
	ctx context.Context, _ gent.LoopData, input PolicySearchInput,
) (*gent.ToolExecutionResponse, error) {
	if input.Query == "" {
		return &gent.ToolExecutionResponse{Status: gent.ToolInvalidArguments,
			Instructions: "query must contain at least one character."}, nil
	}

	results, err := t.index.Search(ctx, input.Query, t.topK)
	if err != nil {
		return nil, fmt.Errorf("policy search failed: %w", err)
	}

	if len(results) == 0 {
		return &gent.ToolExecutionResponse{
			Status: gent.ToolExecuted,
			Parts: []gent.ContentPart{gent.TextPart("No policies found matching your query. " +
				"Try different keywords or a broader search.")},
		}, nil
	}

	var sb strings.Builder
	for i, r := range results {
		p, ok := t.policies[r.Id]
		if !ok {
			continue
		}
		if i > 0 {
			sb.WriteString("\n\n---\n\n")
		}
		switch t.resultMode {
		case SearchResultTitle:
			fmt.Fprintf(&sb, "id: %s\ndescription: %s", p.Id, p.Description)
		case SearchResultSnippet:
			fmt.Fprintf(&sb, "id: %s\n%s", p.Id, r.Snippet)
		default:
			fmt.Fprintf(&sb, "# %s\n\n%s", p.Id, p.FullContent)
		}
	}

	return &gent.ToolExecutionResponse{
		Status: gent.ToolExecuted, Parts: []gent.ContentPart{gent.TextPart(sb.String())},
	}, nil
}

// PolicySuggestion is a suggested policy from [PolicySearchTool.SuggestPolicies].
type PolicySuggestion struct {
	Id          string
	Description string
}

// SuggestPolicies searches for policies relevant to the given conversation text.
// It chunks the text with [search.MarkdownChunker], searches for each chunk, merges
// results by policy ID (keeping the highest score), and returns the top-K suggestions
// by decreasing score, then by increasing policy ID. Returns nil if no policies match.
//
// This is used for pre-populating the system prompt with likely-relevant policy IDs
// before the agent loop starts, so the agent knows which policies to fetch via
// [GetPolicyTool].
func (t *PolicySearchTool) SuggestPolicies(
	ctx context.Context, text string, topK int,
) ([]PolicySuggestion, error) {
	if text == "" {
		return nil, nil
	}

	// Chunk the conversation text into search-sized pieces.
	chunker := &search.MarkdownChunker{
		ChunkSize:  256,
		TokenCount: func(s string) int { return len(s) / 4 },
	}
	chunks := chunker.Chunk(text)
	if len(chunks) == 0 {
		return nil, nil
	}

	// Search for each chunk and merge results by policy ID.
	type scored struct {
		id    string
		score float64
	}
	best := map[string]float64{}
	for _, chunk := range chunks {
		results, err := t.index.Search(ctx, chunk.Text, topK)
		if err != nil {
			return nil, err
		}
		for _, r := range results {
			if r.Score > best[r.Id] {
				best[r.Id] = r.Score
			}
		}
	}

	// Merging chunks through a map loses the fuser's tie order. Restore it before the limit.
	sorted := make([]scored, 0, len(best))
	for id, score := range best {
		sorted = append(sorted, scored{id, score})
	}
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].score != sorted[j].score {
			return sorted[i].score > sorted[j].score
		}
		return sorted[i].id < sorted[j].id
	})
	if topK > 0 && len(sorted) > topK {
		sorted = sorted[:topK]
	}

	suggestions := make([]PolicySuggestion, len(sorted))
	for i, s := range sorted {
		p := t.policies[s.id]
		suggestions[i] = PolicySuggestion{
			Id:          s.id,
			Description: p.Description,
		}
	}
	return suggestions, nil
}

// --- gent.IndexableTool implementation (for SearchChain compatibility) ---

func (t *PolicySearchTool) Domain() string             { return "Policy & Guidance" }
func (t *PolicySearchTool) Categories() []string       { return []string{"lookup", "policy"} }
func (t *PolicySearchTool) Keywords() []string         { return t.keywords }
func (t *PolicySearchTool) SyntheticQueries() []string { return t.syntheticQueries }

// --- GetPolicyTool configuration ---

// WithName sets the tool name. Default: "get_policy".
func (t *GetPolicyTool) WithName(name string) *GetPolicyTool {
	t.name = name
	return t
}

// WithDescription sets the tool description.
func (t *GetPolicyTool) WithDescription(desc string) *GetPolicyTool {
	t.description = desc
	return t
}

// --- gent.Tool[GetPolicyInput] implementation ---

func (t *GetPolicyTool) Name() string        { return t.name }
func (t *GetPolicyTool) Description() string { return t.description }
func (t *GetPolicyTool) Policy() string      { return "" }

func (t *GetPolicyTool) Strict() bool                 { return false }
func (t *GetPolicyTool) OutputSchema() map[string]any { return map[string]any{"type": "string"} }

// Recover returns control to the model because the earlier read was not saved.
func (t *GetPolicyTool) Recover(context.Context, *gent.ToolRecoveryRequest[GetPolicyInput]) (
	*gent.ToolRecoveryResponse, error,
) {
	return &gent.ToolRecoveryResponse{Status: gent.ToolRecoveryUnresolved,
		Instructions: "The earlier policy read was not saved. Request current policy data if needed.",
	}, nil
}

func (t *GetPolicyTool) UnrecoverableErrorInstructions() string { return "" }

func (t *GetPolicyTool) ParameterSchema() map[string]any {
	return schema.Object(map[string]*schema.Property{
		"policy_id": schema.String(
			"The exact policy ID to retrieve " +
				"(e.g., 'cancellation-refund', 'baggage-allowance')",
		).MinLength(1),
	}, "policy_id")
}

func (t *GetPolicyTool) Call(
	ctx context.Context, _ gent.LoopData, input GetPolicyInput,
) (*gent.ToolExecutionResponse, error) {
	if input.PolicyID == "" {
		return &gent.ToolExecutionResponse{Status: gent.ToolInvalidArguments,
			Instructions: "policy_id must contain at least one character."}, nil
	}
	p, ok := t.policies[input.PolicyID]
	if !ok {
		return &gent.ToolExecutionResponse{Status: gent.ToolExecuted,
			Instructions: fmt.Sprintf(
				"Policy %q was not found. Search for an available policy.", input.PolicyID),
		}, nil
	}
	return &gent.ToolExecutionResponse{
		Status: gent.ToolExecuted,
		Parts:  []gent.ContentPart{gent.TextPart(fmt.Sprintf("# %s\n\n%s", p.Id, p.FullContent))},
	}, nil
}

// --- gent.IndexableTool implementation ---

func (t *GetPolicyTool) Domain() string             { return "Policy & Guidance" }
func (t *GetPolicyTool) Categories() []string       { return []string{"lookup", "policy"} }
func (t *GetPolicyTool) Keywords() []string         { return t.keywords }
func (t *GetPolicyTool) SyntheticQueries() []string { return t.syntheticQueries }

// Compile-time checks.
var _ gent.Tool[PolicySearchInput] = (*PolicySearchTool)(nil)
var _ gent.IndexableTool = (*PolicySearchTool)(nil)
var _ gent.Tool[GetPolicyInput] = (*GetPolicyTool)(nil)
var _ gent.IndexableTool = (*GetPolicyTool)(nil)
