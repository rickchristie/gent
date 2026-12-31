package gent

import "fmt"

// Keep each portable exchange in its original order. Preserve the exact context
// blocks seen by the agent, including older versions still present in history.
func (g *messageGroup) summaryMessages() (Messages, error) {
	// Keep the source identity for replay and coverage. The request has its own handles
	// because rendering context or unpaired tool evidence can change the parts and roles.
	prepared := *g
	prepared.messages = make(Messages, 0, len(g.messages))
	prepared.request = make([]*ModelMessage, 0, len(g.messages))
	pairs := summaryToolPairs(g.entry)
	var unpaired []ContentPart
	for i, msg := range g.entry.Messages {
		// Every selected group needs a portable representation. Never grant coverage
		// for opaque evidence alone.
		if len(msg.Parts) == 0 && msg.Continuation != nil {
			return nil, fmt.Errorf("message %d has no portable content", i)
		}
		parts, extra, repaired := summaryParts(RequestParts(g.entry, msg), pairs)
		// A reasoning-only message has no dialogue to send or credit as a source.
		if len(parts) != 0 {
			portable := &ModelMessage{Role: msg.Role, Parts: parts}
			handle := prepared.appendRequest(portable, msg.Metadata)
			// Never let replay undo a repair to an incomplete tool exchange. A provider
			// item can replace the entire assistant message at the wire boundary.
			if msg.Role == ChatMessageTypeAI && !repaired {
				handle.message.Continuation = msg.Continuation
			}
		}
		unpaired = append(unpaired, extra...)
	}
	// An unmatched reply cannot be a native tool message. Keep its evidence outside the
	// request/reply sequence so it cannot interrupt a complete parallel exchange.
	if len(unpaired) != 0 {
		prepared.appendRequest(&ModelMessage{Role: ChatMessageTypeAI, Parts: unpaired}, nil)
	}
	return prepared.messages, nil
}

func (g *messageGroup) appendRequest(
	msg *ModelMessage, metadata map[MessageContentMetadataKey]any,
) *CompactionMessage {
	handle := &CompactionMessage{
		group: g, index: len(g.messages),
		message: &MessageContent{Role: msg.Role, Parts: msg.Parts, Metadata: metadata},
	}
	g.request = append(g.request, msg)
	g.messages = append(g.messages, handle)
	return handle
}

// Preserve native request and reply parts, including files and cache hints. A partial
// exchange in custom history must never acquire a result from a different attempt.
func summaryParts(input []ContentPart, pairs map[string]summaryMatch) (
	parts, unpaired []ContentPart, repaired bool,
) {
	start := 0
	for i, original := range input {
		part := original
		switch v := summaryPart(original).(type) {
		case *AssistantContent:
			// Without the native continuation an adapter can turn reasoning into
			// ordinary dialogue, or an invalid empty text block for signed thinking.
			// Keep the original item on the history entry for replay and inspection.
			if v.Type != AssistantContentReasoning {
				continue
			}
			part = nil
		case ModelToolCallRequest:
			if pairs[v.ID].paired {
				continue
			}
			repaired = true
			part = TextPart(unknownCall(v))
		case *ModelToolCallResponse:
			repaired = true
			if pairs[v.ToolCallID()].paired {
				continue
			}
			label := fmt.Sprintf("\nUnpaired tool result %q (%s):\n", v.ToolCallID(), v.Name())
			unpaired = append(unpaired, TextPart(label))
			unpaired = append(unpaired, v.Parts()...)
			part = nil
		default:
			continue
		}
		if parts == nil {
			parts = make([]ContentPart, 0, len(input))
		}
		parts = append(parts, input[start:i]...)
		if part != nil {
			parts = append(parts, part)
		}
		start = i + 1
	}
	if parts == nil {
		return input, nil, repaired
	}
	return append(parts, input[start:]...), unpaired, repaired
}

// Cache hints affect request handling only. Both passes must see the same parts.
func summaryPart(p ContentPart) ContentPart {
	for {
		switch value := p.(type) {
		case CachedContent:
			p = value.ContentPart
		case *CachedContent:
			p = value.ContentPart
		case *ModelToolCallRequest:
			return *value
		default:
			return p
		}
	}
}

type summaryMatch struct {
	name   string
	paired bool
}

// Provider IDs can repeat across exchanges. Pair within this group alone. An empty
// match reserves an ambiguous ID so no subsequent call or reply can claim it.
func summaryToolPairs(entry *HistoryEntry) map[string]summaryMatch {
	// A native exchange needs separate assistant and tool messages.
	if len(entry.Messages) < 2 {
		return nil
	}
	matches := make(map[string]summaryMatch)
	for _, msg := range entry.Messages {
		for _, part := range msg.Parts {
			switch v := summaryPart(part).(type) {
			case ModelToolCallRequest:
				_, seen := matches[v.ID]
				if seen || v.ID == "" || v.FunctionCall == nil || msg.Role != ChatMessageTypeAI {
					matches[v.ID] = summaryMatch{}
					continue
				}
				matches[v.ID] = summaryMatch{name: v.FunctionCall.Name}
			case *ModelToolCallResponse:
				id := v.ToolCallID()
				match := matches[id]
				if match.paired || match.name == "" || match.name != v.Name() ||
					msg.Role != ChatMessageTypeTool {
					matches[id] = summaryMatch{}
					continue
				}
				match.paired = true
				matches[id] = match
			}
		}
	}
	return matches
}

func unknownCall(call ModelToolCallRequest) string {
	const unknown = "\nNo unique matching result in this group. Outcome unknown.\n"
	if call.FunctionCall == nil {
		return fmt.Sprintf("Tool call %q (%s)", call.ID, call.Type) + unknown
	}
	fn := call.FunctionCall
	return fmt.Sprintf("Tool call %q: %s\nRequested arguments: %s", call.ID, fn.Name,
		fn.Arguments) + unknown
}
