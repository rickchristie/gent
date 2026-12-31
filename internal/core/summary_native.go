package gent

import (
	"reflect"
	"slices"
)

// A summary role can resolve to a different provider on each call. Keep the selection
// local to this call. The archived request records only what the adapter can use.
type summaryInput struct {
	messages   []*ModelMessage
	selection  Messages
	provider   string
	accept     func(string, *CallOptions, *ProviderContinuation) bool
	toolChoice string
	delivered  bool
}

// BindSummaryReplay lets a bundled adapter choose which of its own continuations it can
// replay. Other adapters receive the ordinary portable conversation.
func BindSummaryReplay(request *ModelCallRequest, provider string,
	accept func(string, *CallOptions, *ProviderContinuation) bool,
) {
	if input := request.Options.summary; input != nil {
		input.provider, input.accept = provider, accept
	}
}

// BindSummaryTools lets an adapter keep the last request's definitions as part of
// the prompt prefix. The adapter must select a mode that disables tool calls.
func BindSummaryTools(request *ModelCallRequest, disabledChoice string) {
	if input := request.Options.summary; input != nil {
		input.toolChoice = disabledChoice
	}
}

// Use the effective request from this iteration, including changes made by Hooks.
// The same evidence is available after recovery. Resolving the catalog again could
// expose different tools or change their order after a search.
func (execCtx *ExecutionContext) summaryTools(provider, model string) []*ToolDefinition {
	contextId, turnId, iteration := execCtx.ContextId(), execCtx.TurnId(), execCtx.Iteration()
	execCtx.run.mu.RLock()
	defer execCtx.run.mu.RUnlock()
	for _, event := range slices.Backward(execCtx.run.view.Activity) {
		if event.Type != "model_call_finished" || event.ContextId != contextId ||
			event.TurnId != turnId || event.Iteration != iteration {
			continue
		}
		call := event.Payload.(*AfterModelCallEvent)
		if call.StreamTopicId == "compaction" {
			continue
		}
		if call.Error != nil || call.Response == nil || call.Request == nil ||
			call.Provider != provider || call.Request.Options.Model != model {
			return nil
		}
		return call.Request.Options.Tools
	}
	return nil
}

// Run after Hooks, before saving the effective request. A changed message must not be
// replaced by the original provider item or suppress work in a later summary.
func (input *summaryInput) prepare(execCtx *ExecutionContext, request *ModelCallRequest) {
	input.delivered = reflect.DeepEqual(input.messages, request.Messages)
	if !input.delivered || input.accept == nil {
		return
	}
	options := &request.Options
	if input.toolChoice != "" && options.Tools == nil && options.ToolChoice == nil {
		if tools := execCtx.summaryTools(input.provider, options.Model); len(tools) > 0 {
			options.Tools, options.ToolChoice = tools, input.toolChoice
		}
	}
	var native []*ModelMessage
	for i, handle := range input.selection {
		msg := handle.message
		saved := msg.Continuation
		if saved == nil || saved.Provider != input.provider || len(saved.FileItems) > 0 {
			continue
		}
		model, _ := msg.Metadata[continuationModel].(string)
		if model == "" || !input.accept(model, &request.Options, saved) {
			continue
		}
		// Keep portable messages independent for strategies that reuse a selection.
		if native == nil {
			native = slices.Clone(request.Messages)
		}
		copy := *native[i]
		copy.Continuation = saved
		native[i] = &copy
	}
	if native != nil {
		request.Messages = native
	}
}
