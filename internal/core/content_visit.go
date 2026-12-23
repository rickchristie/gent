package gent

import (
	"maps"
	"slices"
)

// Visit only model content. Application metadata, private codec payloads, and native JSON use
// their own contracts. One nested part can occur inside a cache, assistant group, or tool reply.
func visitContent(parts []ContentPart, visit func(ContentPart)) {
	for _, part := range parts {
		if nilContentPart(part) {
			continue
		}
		switch p := part.(type) {
		case *AssistantContent:
			visitContent(p.Content, visit)
		case *ModelToolCallResponse:
			visitContent(p.Parts(), visit)
		case CachedContent:
			visitContent([]ContentPart{p.ContentPart}, visit)
		case *CachedContent:
			visitContent([]ContentPart{p.ContentPart}, visit)
		default:
			visit(part)
		}
	}
}

func visitNativeFiles(native *ProviderContinuation, visit func(ContentPart)) {
	if native == nil {
		return
	}
	// Native files use sparse item indexes. Only multiple items need a sort to keep
	// provider order. Avoid allocating an index for the common single-item response.
	if len(native.FileItems) <= 1 {
		for _, item := range native.FileItems {
			visitNativeItem(item, visit)
		}
		return
	}
	for _, index := range slices.Sorted(maps.Keys(native.FileItems)) {
		visitNativeItem(native.FileItems[index], visit)
	}
}

func visitNativeItem(item *NativeFileItem, visit func(ContentPart)) {
	if item == nil {
		return
	}
	if item.Exact != nil {
		visit(item.Exact)
	}
	for _, ref := range item.Files {
		if ref != nil {
			visit(ref)
		}
	}
}

func visitMessages(messages []*ModelMessage, visit func(ContentPart)) {
	for _, message := range messages {
		if message != nil {
			visitContent(message.Parts, visit)
			visitNativeFiles(message.Continuation, visit)
		}
	}
}

func visitInstructions(checkpoint *Checkpoint, visit func(ContentPart)) {
	for i := range checkpoint.Contexts {
		visitMessages(checkpoint.Contexts[i].Instructions, visit)
	}
}

func visitHistoryEntry(entry *HistoryEntry, visit func(ContentPart)) {
	for _, msg := range entry.Messages {
		if msg != nil {
			visitContent(msg.Parts, visit)
			visitNativeFiles(msg.Continuation, visit)
		}
	}
}

func visitResultParts(parts []ContentPart, refusal *ModelRefusal, visit func(ContentPart)) {
	visitContent(parts, visit)
	if refusal != nil {
		visitContent(refusal.Content, visit)
	}
}

func visitOutcomeParts(outcome *SavedOutcome, visit func(ContentPart)) {
	if outcome != nil && outcome.Result != nil {
		visitResultParts(outcome.Result.Output, outcome.Result.Refusal, visit)
	}
}

func (data *runStateData) visitRetainedParts(visit func(ContentPart)) {
	if data.Checkpoint != nil {
		visitInstructions(data.Checkpoint, visit)
	}
	for _, entry := range data.History.Entries {
		visitHistoryEntry(entry, visit)
	}
	visitOutcomeParts(data.LastOutcome, visit)
	// Only evidence retained for recovery is part of the next batch's addressing scope.
	for _, event := range data.Evidence {
		visitModelEventParts(event.Payload, visit)
	}
}

func visitModelEventParts(payload any, visit func(ContentPart)) {
	switch call := payload.(type) {
	case *BeforeModelCallEvent:
		visitRequestParts(call.Request, visit)
	case *AfterModelCallEvent:
		visitRequestParts(call.Request, visit)
		if call.Response == nil {
			return
		}
		for _, choice := range call.Response.Choices {
			if choice != nil {
				visitResultParts(choice.Parts, choice.Completion.Refusal, visit)
				visitNativeFiles(choice.Continuation, visit)
			}
		}
	case *StreamChunk:
		visitContent(call.Content, visit)
	case *OutputValidationEvent:
		visitContent(call.Steering, visit)
	}
}

func visitRequestParts(request *ModelCallRequest, visit func(ContentPart)) {
	if request != nil {
		visitMessages(request.Messages, visit)
	}
}

// A released v4 writer could carry forward inline media. Permit those exact saved bodies
// during continuation. New task admission always requires storage for incoming files.
func retainedInlineIDs(data *runStateData, task *Task) map[string]bool {
	var ids map[string]bool
	visit := func(part ContentPart) {
		var file BinaryContent
		switch v := part.(type) {
		case BinaryContent:
			file = v
		case *BinaryContent:
			file = *v
		default:
			return
		}
		if ids == nil {
			ids = make(map[string]bool)
		}
		ids[fileDigest(file.Data)] = true
	}
	data.visitRetainedParts(visit)
	visitMessages(task.Messages, visit)
	return ids
}
