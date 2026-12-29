package toolchain

import (
	"encoding/json"
	"fmt"

	"github.com/rickchristie/gent"
)

func executeTestCode(chain *JsToolChainWrapper, execCtx *gent.ExecutionContext,
	code string,
) ([]*gent.ToolCallRecord, error) {
	args, err := json.Marshal(map[string]string{"code": code})
	if err != nil {
		return nil, err
	}
	calls := []*gent.ModelToolCallRequest{nativeCall("run_code", string(args))}
	return executeToolPlan(execCtx, chain, calls)
}

func executeToolPlan(execCtx *gent.ExecutionContext, chain gent.ToolChain,
	calls []*gent.ModelToolCallRequest) ([]*gent.ToolCallRecord, error) {
	plan, err := chain.PrepareCalls(execCtx, calls)
	if err != nil {
		return nil, err
	}
	for plan.NextCall < len(plan.Calls) {
		if _, err := chain.ExecuteNext(execCtx, plan); err != nil {
			return nil, fmt.Errorf("execute tool %d: %w", plan.NextCall, err)
		}
	}
	return plan.Results, nil
}
