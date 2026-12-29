package gent

import (
	"fmt"
	"strings"
)

// The strategy can know its retention decision before Compose. Track exact versions
// from this session. A refreshed draft and the original can share a source ID.
func (s *CompactionSession) summaryRetention(msgs Messages) (map[*messageGroup]bool, error) {
	if msgs == nil {
		return nil, nil
	}
	groups, err := s.groups(msgs)
	if err != nil {
		return nil, fmt.Errorf("gent: summary retention: %w", err)
	}
	kept := make(map[*messageGroup]bool, len(groups))
	for _, g := range groups {
		kept[g] = true
	}
	return kept, nil
}

func hasSeparateRecords(remaining map[*messageGroup]bool) bool {
	for g := range remaining {
		// A notice about omitted prompts is not additional work outside the summary.
		if g.entry.Metadata[noticeKey] == nil && g.entry.Metadata[otherNoticeKey] == nil {
			return true
		}
	}
	return false
}

// Remove presented groups from the local set. Its remainder identifies records that the
// next agent sees separately, including recent exchanges that the summarizer cannot see.
func summaryText(groups []*messageGroup, retained map[*messageGroup]bool) string {
	var sb strings.Builder
	for i, g := range groups {
		fmt.Fprintf(&sb, "### Message %d\n", i+1)
		if !g.summary {
			fmt.Fprintf(&sb, "Source: %s\n", summarySource(g))
		}
		if retained != nil {
			if retained[g] {
				sb.WriteString("Retention: Retained\n")
			} else {
				sb.WriteString("Retention: Omitted after compaction\n")
			}
			delete(retained, g)
		}
		sb.WriteByte('\n')
		sb.WriteString(extractText(g.entry))
		sb.WriteString("\n\n")
	}
	return sb.String()
}

// A role alone cannot distinguish an assistant message in a Task from agent activity,
// or a user instruction from application data or framework guidance.
func summarySource(g *messageGroup) string {
	source := taskOrigin(g.entry)
	switch {
	case source.Key != "" && g.task:
		return "Current application context (data)"
	case source.Key != "":
		return "Earlier application context (data)"
	case g.task:
		return "Current Task"
	case g.entry.Origin == RecordUserInput:
		return "Earlier user message"
	case source.TurnId != "":
		return "Earlier task dialogue"
	case g.entry.Origin == RecordSystemInjected:
		return "Injected guidance"
	case g.entry.Origin == RecordRetrievedHistory:
		return "Retrieved history"
	case g.entry.Origin == RecordCompactedModified:
		return "Edited history"
	default:
		return "Agent execution"
	}
}

// extractText keeps request order and puts each matched result next to its call.
// Use only the model-facing messages. Private tool records can hold other data.
func extractText(entry *HistoryEntry) string {
	var parts []string
	pairs := summaryToolPairs(entry)
	for _, msg := range entry.Messages {
		if taskOrigin(entry).Key != "" {
			parts = append(parts, ContentText(msg.Parts))
			continue
		}
		start := len(parts)
		parts = append(parts, "Role: "+string(msg.Role))
		for i, part := range msg.Parts {
			switch value := summaryPart(part).(type) {
			case *AssistantContent:
				parts = append(parts, "Assistant item: "+string(value.Type),
					ContentTextData(value.Content))
			case TextContent:
				// The next summarizer needs the prior work, without the agent introduction.
				// A real user can quote the same text. Preserve all of their message.
				if i == 0 && entry.Kind == HistorySummary &&
					entry.Origin == RecordCompactedSynthetic && msg.Role == ChatMessageTypeHuman {
					value.Text = strings.TrimPrefix(value.Text, summaryIntroduction)
				}
				if value.Text != "" {
					parts = append(parts, value.Text)
				}
			case ModelToolCallRequest:
				parts = append(parts, summaryCall(value, pairs[value.ID]))
			case *ModelToolCallResponse:
				if pairs[value.ToolCallID()] == nil {
					parts = append(parts, fmt.Sprintf("Unpaired tool result %q: %s\n%s",
						value.ToolCallID(), value.Name(), ContentTextData(value.Parts())))
				}
			}
		}
		// The tool role has no separate content when all replies were paired above.
		if len(parts) == start+1 && msg.Role == ChatMessageTypeTool {
			parts = parts[:start]
		}
	}
	return strings.Join(parts, "\n")
}

// Cache hints affect request handling only. Both passes must see the same parts.
func summaryPart(p ContentPart) ContentPart {
	for {
		switch value := p.(type) {
		case CachedContent:
			p = value.ContentPart
		case *CachedContent:
			p = value.ContentPart
		case *TextContent:
			return *value
		case *ModelToolCallRequest:
			return *value
		default:
			return p
		}
	}
}

// Provider IDs can repeat across exchanges. Pair within this group alone. A parallel
// reply can arrive out of order, and a name alone does not identify a particular call.
func summaryToolPairs(entry *HistoryEntry) map[string]*ModelToolCallResponse {
	var names map[string]string
	var replies map[string]*ModelToolCallResponse
	for _, msg := range entry.Messages {
		for _, part := range msg.Parts {
			switch v := summaryPart(part).(type) {
			case ModelToolCallRequest:
				if names == nil {
					names = make(map[string]string)
				}
				if _, seen := names[v.ID]; seen || v.FunctionCall == nil {
					names[v.ID] = ""
				} else {
					names[v.ID] = v.FunctionCall.Name
				}
			case *ModelToolCallResponse:
				if replies == nil {
					replies = make(map[string]*ModelToolCallResponse)
				}
				id := v.ToolCallID()
				if _, seen := replies[id]; seen {
					replies[id] = nil
				} else {
					replies[id] = v
				}
			}
		}
	}
	for id, reply := range replies {
		if id == "" || reply == nil || names[id] == "" || names[id] != reply.Name() {
			delete(replies, id)
		}
	}
	return replies
}

func summaryCall(call ModelToolCallRequest, reply *ModelToolCallResponse) string {
	const unknown = "\n  No unique matching result in this record. Outcome unknown."
	if call.FunctionCall == nil {
		return fmt.Sprintf("Tool call %q (%s)", call.ID, call.Type) + unknown
	}
	fn := call.FunctionCall
	block := fmt.Sprintf("Tool call %q: %s\n  Requested arguments: %s", call.ID, fn.Name,
		strings.ReplaceAll(fn.Arguments, "\n", "\n    "))
	if reply == nil {
		return block + unknown
	}
	result := strings.ReplaceAll(ContentTextData(reply.Parts()), "\n", "\n    ")
	return block + fmt.Sprintf("\n  Tool result for %q: %s", call.ID, result)
}

// Text carries role and call attribution. Keep non-text context as native parts so the summary
// model can inspect covered media and structured values through its normal adapter contract.
// A provider that cannot consume a part uses its configured unsupported-media policy.
func summaryAttachments(groups []*messageGroup) []*ModelMessage {
	var messages []*ModelMessage
	for i, g := range groups {
		messages = append(messages, summaryEntryAttachments(g.entry,
			fmt.Sprintf("selected record %d", i+1))...)
	}
	return messages
}

func summaryEntryAttachments(entry *HistoryEntry, source string) []*ModelMessage {
	var messages []*ModelMessage
	for index, message := range entry.Messages {
		var attachments []ContentPart
		// A single provider message can contain replies to several calls. Keep each
		// file with its own call ID, including when the replies arrive out of order.
		flush := func(tool string) {
			if len(attachments) == 0 {
				return
			}
			label := fmt.Sprintf("Attached context from %s, message %d, role %s%s:",
				source, index, message.Role, tool)
			messages = append(messages, &ModelMessage{Role: ChatMessageTypeHuman,
				Parts: append([]ContentPart{TextPart(label)}, attachments...)})
			attachments = nil
		}
		for _, part := range message.Parts {
			if reply, ok := summaryPart(part).(*ModelToolCallResponse); ok {
				flush("")
				attachments = summaryNonText(reply)
				if len(attachments) > 0 {
					flush(fmt.Sprintf(", tool result %q (%s)", reply.ToolCallID(), reply.Name()))
				}
				continue
			}
			attachments = append(attachments, summaryNonText(part)...)
		}
		flush("")
	}
	return messages
}

func summaryNonText(part ContentPart) []ContentPart {
	switch part := part.(type) {
	case *AssistantContent:
		var parts []ContentPart
		for _, inner := range part.Content {
			parts = append(parts, summaryNonText(inner)...)
		}
		return parts
	case TextContent, *TextContent, ModelToolCallRequest, *ModelToolCallRequest:
		return nil
	case *ModelToolCallResponse:
		var parts []ContentPart
		for _, value := range part.Parts() {
			parts = append(parts, summaryNonText(value)...)
		}
		return parts
	case CachedContent:
		if len(summaryNonText(part.ContentPart)) == 0 {
			return nil
		}
	case *CachedContent:
		if len(summaryNonText(part.ContentPart)) == 0 {
			return nil
		}
	}
	return []ContentPart{part}
}
