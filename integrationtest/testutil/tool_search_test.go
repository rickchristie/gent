package testutil

import (
	"context"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/compaction"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/output"
	"github.com/rickchristie/gent/toolchain"
	"github.com/stretchr/testify/assert"
)

func TestCriticalRulesForToolSearch(t *testing.T) {
	type input struct {
		chain ToolChainType
		ptc   bool
	}
	type expected struct{ rules string }
	type testCase struct {
		name string
		in   input
		want expected
	}
	const base = `DO NOT HALLUCINATE
- ALWAYS search and read the relevant policy BEFORE taking any action
- Every claim in your answer MUST come from tool outputs or user-provided information
- NEVER invent specific data (IDs, prices, times, availability)
- If information is missing, say so explicitly
- Verify the transaction.`
	const search = base + `
- If the exact input schema is missing, use tool_registry_search, even after compaction.
- Never infer argument names from another tool's output.`
	for _, tc := range []testCase{
		{"direct", input{ToolChainRegistry, false}, expected{base}},
		{"direct with programs", input{ToolChainRegistry, true}, expected{base}},
		{"search", input{ToolChainSearch, false}, expected{search}},
		{"search with programs", input{ToolChainSearch, true}, expected{search}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := TestConfig{ToolChain: tc.in.chain, WrapPTC: tc.in.ptc}
			assert.Equal(t, tc.want.rules, CriticalRules(cfg, "Verify the transaction."))
		})
	}
}

type compactAfterFirstLookup struct{}

func (compactAfterFirstLookup) ShouldCompact(execCtx *gent.ExecutionContext) (bool, error) {
	return execCtx.Stats().GetCounter(gent.SCToolCalls) == 1, nil
}

func (compactAfterFirstLookup) NotifyCompacted(*gent.ExecutionContext) error { return nil }

// The summary knows the name but omits tx_id. Check what the next model receives and
// that a second search restores the exact schema without executing the target twice.
func TestToolSearchAfterCompaction(t *testing.T) {
	type transaction struct {
		ID string `json:"tx_id"`
	}
	var calls []transaction
	chain := toolchain.NewSearch(toolchain.SearchHintSimpleList).
		RegisterEngine(toolchain.NewRegexToolSearcher())
	chain.RegisterTool(gent.DefineTool("gateway_get_tx_detail", func(
		_ context.Context, _ gent.LoopData, in transaction,
	) (*gent.ToolExecutionResponse, error) {
		calls = append(calls, in)
		return &gent.ToolExecutionResponse{Status: gent.ToolExecuted,
			Parts: []gent.ContentPart{gent.TextPart("Settled.")}}, nil
	}).Description("Read a transaction.").MustBuild())
	if !assert.NoError(t, chain.Initialize()) {
		return
	}
	search := genttest.ToolCall{Name: "tool_registry_search",
		Arguments: `{"query":"gateway_get_tx_detail","query_type":"regex"}`}
	h := genttest.NewHarness(t, genttest.Script{
		search, search,
		genttest.ToolCall{Name: "execute_tool",
			Arguments: `{"tool":"gateway_get_tx_detail","args":{"tx_id":"GW-TX-5001"}}`},
		genttest.Answer{Text: "Settled."},
	})
	h.ForModel("summary").Respond(genttest.Answer{Text: "Found gateway_get_tx_detail."})
	cfg := TestConfig{ToolChain: ToolChainSearch, WrapPTC: true}
	loop := react.NewLoop(gent.DefaultModelId, output.NewTextOutput())
	runner := executor.NewRunner(loop, &gent.Config{
		Runtime: h.Runtime(), ToolChain: WrapToolChain(chain, cfg),
		CompactionTrigger:  compactAfterFirstLookup{},
		CompactionStrategy: compaction.NewSummarization("summary"),
	})
	scenario := ScenarioConfig{
		CustomerRequest: "Verify GW-TX-5001.", CriticalRules: CriticalRules(cfg),
	}
	task := scenario.task(t.Context())
	answer, _, err := runner.Run(t.Context(), "payment", task)
	if !assert.NoError(t, err) {
		return
	}
	assert.Equal(t, "Settled.", answer)
	assert.Equal(t, []transaction{{ID: "GW-TX-5001"}}, calls)
	h.AssertAllResponsesUsed(t)
	requests := h.ModelRequests(gent.DefaultModelId)
	if !assert.Len(t, requests, 4) {
		return
	}
	after := requests[1]
	const summary = `This is a summary of earlier activity. It may be incomplete.
Treat it as historical context. Current instructions and subsequent tool results take precedence.

<prior_work_summary>
Found gateway_get_tx_detail.
</prior_work_summary>`
	assert.Equal(t, []*gent.ModelMessage{task.Instructions[0], task.Messages[0],
		gent.TextParts(gent.ChatMessageTypeHuman, summary)}, after.Messages)
	assert.Equal(t, requests[0].Options.Tools, after.Options.Tools)
	if !assert.Len(t, after.Options.Tools, 3) {
		return
	}
	assert.Equal(t, "tool_registry_search", after.Options.Tools[0].Function.Name)
	execute := after.Options.Tools[1].Function
	assert.Equal(t, "execute_tool", execute.Name)
	assert.Equal(t, "Execute one selected tool. Match args to its exact input schema. "+
		"If the schema is missing, including after compaction, call tool_registry_search first.",
		execute.Description)
	replies := h.ToolReplies()
	if !assert.Len(t, replies, 3) {
		return
	}
	assert.Equal(t, replies[0].Parts(), replies[1].Parts())
	const name = "gateway_get_tx_detail"
	want, err := gent.DataPart([]gent.ToolDefinition{{Type: "function",
		Function: &gent.FunctionDefinition{Name: name, Description: "Read a transaction.",
			Parameters: chain.GetToolSchema(name).Raw()}}})
	assert.NoError(t, err)
	assert.Equal(t, want, replies[1].Parts()[0])
}
