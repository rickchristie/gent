package genttest

import (
	"context"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/toolchain"
)

// Each native call carries its script step ID into the saved plan. Select the real registry
// for that step so two calls to the same named tool can have different results after restore.
type scriptTools struct {
	*toolchain.Registry
	operations map[string]*toolchain.Registry
}

func (s Script) toolChain() gent.ToolChain {
	chain := &scriptTools{Registry: toolchain.New(), operations: map[string]*toolchain.Registry{}}
	seen := make(map[string]bool)
	for i, step := range s {
		call, ok := step.(ToolCall)
		if !ok {
			continue
		}
		tool := gent.DefineTool(call.Name, func(context.Context, gent.LoopData, map[string]any) (
			*gent.ToolExecutionResponse, error,
		) {
			if call.Err != nil {
				return nil, call.Err
			}
			return &gent.ToolExecutionResponse{Status: gent.ToolExecuted, Parts: call.Result}, nil
		}).ParameterSchema(nil).Recovery(func(
			context.Context, *gent.ToolRecoveryRequest[map[string]any],
		) (
			*gent.ToolRecoveryResponse, error,
		) {
			// The local lookup has no durable external effect to claim as completed.
			return &gent.ToolRecoveryResponse{Status: gent.ToolRecoveryUnresolved,
				Instructions: "The interrupted tool result is unknown."}, nil
		}).MustBuild()
		registry := toolchain.New()
		registry.RegisterTool(tool)
		chain.operations[toolID(i)] = registry
		if !seen[call.Name] {
			chain.RegisterTool(tool)
			seen[call.Name] = true
		}
	}
	return chain
}

func (c *scriptTools) ExecuteNext(execCtx *gent.ExecutionContext, plan *gent.ToolPlan,
	format gent.TextFormat,
) (*gent.ToolCallRecord, error) {
	if plan.NextCall >= 0 && plan.NextCall < len(plan.Calls) {
		if handler := c.operations[plan.Calls[plan.NextCall].ModelCallID]; handler != nil {
			return handler.ExecuteNext(execCtx, plan, format)
		}
	}
	return c.Registry.ExecuteNext(execCtx, plan, format)
}
