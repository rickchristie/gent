package gent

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
	for _, item := range native.FileItems {
		if item == nil {
			continue
		}
		if item.Exact != nil {
			visit(item.Exact)
		}
		for _, ref := range item.Files {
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

func (data *runStateData) visitRetainedParts(visit func(ContentPart)) {
	if checkpoint := data.Checkpoint; checkpoint != nil {
		for _, c := range checkpoint.Contexts {
			visitMessages(c.Instructions, visit)
		}
	}
	for _, entry := range data.History.Entries {
		for _, msg := range entry.Messages {
			visitContent(msg.Parts, visit)
			visitNativeFiles(msg.Continuation, visit)
		}
	}
	if outcome := data.LastOutcome; outcome != nil && outcome.Result != nil {
		visitContent(outcome.Result.Output, visit)
		if refusal := outcome.Result.Refusal; refusal != nil {
			visitContent(refusal.Content, visit)
		}
	}
	// Only evidence retained for recovery is part of the next batch's addressing scope.
	for _, event := range data.Evidence {
		switch call := event.Payload.(type) {
		case *BeforeModelCallEvent:
			visitRequestParts(call.Request, visit)
		case *AfterModelCallEvent:
			visitRequestParts(call.Request, visit)
			if call.Response != nil {
				for _, choice := range call.Response.Choices {
					if choice != nil {
						visitContent(choice.Parts, visit)
						if refusal := choice.Completion.Refusal; refusal != nil {
							visitContent(refusal.Content, visit)
						}
						visitNativeFiles(choice.Continuation, visit)
					}
				}
			}
		case *StreamChunk:
			visitContent(call.Content, visit)
		case *OutputValidationEvent:
			visitContent(call.Steering, visit)
		}
	}
}

func visitRequestParts(request *ModelCallRequest, visit func(ContentPart)) {
	if request != nil {
		visitMessages(request.Messages, visit)
	}
}

// A released v3 checkpoint can contain inline files even when the application never configured
// a store. Permit exactly those original bodies in subsequent requests. Fresh task admission
// always requires storage for incoming bytes, even on a worker restored from v3.
func legacyFileIDs(data *runStateData, task *Task) map[string]bool {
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
		ids[fileID(file.Data)] = true
	}
	data.visitRetainedParts(visit)
	visitMessages(task.Messages, visit)
	return ids
}
