package gent

import (
	"reflect"
	"slices"
)

// A summary role can resolve to a different provider on each call. Keep the selection
// local to this call. The archived request records only what the adapter can use.
type summaryInput struct {
	messages  []*ModelMessage
	selection Messages
	provider  string
	accept    func(string, *CallOptions, *ProviderContinuation) bool
	delivered bool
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

// Run after Hooks, before saving the effective request. A changed message must not be
// replaced by the original provider item or suppress work in a later summary.
func (input *summaryInput) prepare(request *ModelCallRequest) {
	input.delivered = reflect.DeepEqual(input.messages, request.Messages)
	if !input.delivered || input.accept == nil {
		return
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
