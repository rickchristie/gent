package models

import (
	"github.com/rickchristie/gent"
	core "github.com/rickchristie/gent/internal/core"
)

// PrepareRequest resolves SharedLocalSearch and native definitions for this request.
func (m *Responses) PrepareRequest(execCtx *gent.ExecutionContext, request *gent.ModelCallRequest,
	chain gent.ToolChain,
) (*gent.ModelCallRequest, error) {
	core.BindSummaryReplay(request, m.Provider(), m.replaySummary)
	return gent.PrepareModelRequest(execCtx, request, chain)
}

// PrepareRequest resolves SharedLocalSearch and native definitions for this request.
func (m *Chat) PrepareRequest(execCtx *gent.ExecutionContext, request *gent.ModelCallRequest,
	chain gent.ToolChain,
) (*gent.ModelCallRequest, error) {
	core.BindSummaryReplay(request, m.Provider(), replayChatSummary)
	return gent.PrepareModelRequest(execCtx, request, chain)
}

// PrepareRequest resolves SharedLocalSearch and native definitions for this request.
func (m *Anthropic) PrepareRequest(execCtx *gent.ExecutionContext, request *gent.ModelCallRequest,
	chain gent.ToolChain,
) (*gent.ModelCallRequest, error) {
	core.BindSummaryReplay(request, m.Provider(), replayAnthropicSummary)
	// Claude binds signed thinking to the tool definitions. Tool choice can change
	// without breaking that prefix, so the summary can read the tools but cannot call them.
	core.BindSummaryTools(request, "none")
	return gent.PrepareModelRequest(execCtx, request, chain)
}

// PrepareRequest resolves the catalog and checks the effective Gemini function declarations.
func (m *generateContentModel) PrepareRequest(execCtx *gent.ExecutionContext,
	request *gent.ModelCallRequest, chain gent.ToolChain,
) (*gent.ModelCallRequest, error) {
	core.BindSummaryReplay(request, m.Provider(), replayGeminiSummary)
	return prepareFunctionTools(execCtx, request, chain, checkGeminiFunctions)
}

// PrepareRequest resolves the catalog and checks the effective Ollama function declarations.
func (m *Ollama) PrepareRequest(execCtx *gent.ExecutionContext, request *gent.ModelCallRequest,
	chain gent.ToolChain,
) (*gent.ModelCallRequest, error) {
	core.BindSummaryReplay(request, m.Provider(), replayChatSummary)
	return prepareFunctionTools(execCtx, request, chain, checkOllamaFunctions)
}

// A catalog replaces explicit tools. Check the resolved definitions here and check again at
// generation because direct callers and BeforeModelCall Hooks can supply different definitions.
func prepareFunctionTools(execCtx *gent.ExecutionContext, request *gent.ModelCallRequest,
	chain gent.ToolChain, check func([]*gent.ToolDefinition) error,
) (*gent.ModelCallRequest, error) {
	prepared, err := gent.PrepareModelRequest(execCtx, request, chain)
	if err != nil {
		return nil, err
	}
	if err := check(prepared.Options.Tools); err != nil {
		return nil, err
	}
	return prepared, nil
}
