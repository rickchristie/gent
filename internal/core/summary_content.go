package gent

import (
	"fmt"
	"strings"
)

// extractText keeps text and tool evidence in message order. Media stays in the original entry.
func extractText(entry *HistoryEntry) string {
	var parts []string
	for _, msg := range entry.Messages {
		if taskOrigin(entry).Key != "" {
			parts = append(parts, "Current application context (data)", ContentText(msg.Parts))
			continue
		}
		parts = append(parts, "Role: "+string(msg.Role))
		parts = appendSummaryText(parts, msg.Parts)
	}
	return strings.Join(parts, "\n")
}

func appendSummaryText(parts []string, content []ContentPart) []string {
	for _, part := range content {
		switch value := part.(type) {
		case CachedContent:
			// Cache hints change request handling, not the content covered by a summary. Unwrap
			// them before retention can remove the original text from the active context.
			parts = appendSummaryText(parts, []ContentPart{value.ContentPart})
		case *CachedContent:
			parts = appendSummaryText(parts, []ContentPart{value.ContentPart})
		case *AssistantContent:
			parts = append(parts, "Assistant item: "+string(value.Type),
				ContentTextData(value.Content))
		case TextContent:
			if value.Text != "" {
				parts = append(parts, value.Text)
			}
		case *TextContent:
			if value.Text != "" {
				parts = append(parts, value.Text)
			}
		case ModelToolCallRequest:
			text := fmt.Sprintf("Tool call %q (%s)", value.ID, value.Type)
			if value.FunctionCall != nil {
				text = fmt.Sprintf("Tool call %q: %s\nArguments: %s", value.ID,
					value.FunctionCall.Name, value.FunctionCall.Arguments)
			}
			parts = append(parts, text)
		case *ModelToolCallRequest:
			parts = appendSummaryText(parts, []ContentPart{*value})
		case *ModelToolCallResponse:
			parts = append(parts, fmt.Sprintf("Tool result %q: %s\n%s", value.ToolCallID(),
				value.Name(), ContentTextData(value.Parts())))
		}
	}
	return parts
}

// extractTextFromEntries extracts text from multiple entries, with numbered message headings.
func extractTextFromEntries(
	entries []*HistoryEntry,
) string {
	var sb strings.Builder
	for i, entry := range entries {
		fmt.Fprintf(&sb, "### Message %d\n\n", i+1)
		sb.WriteString(extractText(entry))
		sb.WriteString("\n\n")
	}
	return sb.String()
}

// Text carries role and call attribution. Keep non-text context as native parts so the summary
// model can inspect covered media and structured values through its normal adapter contract.
// A provider that cannot consume a part uses its configured unsupported-media policy.
func summaryAttachments(entries []*HistoryEntry) []*ModelMessage {
	var messages []*ModelMessage
	for _, entry := range entries {
		messages = append(messages, summaryEntryAttachments(entry,
			fmt.Sprintf("entry %q", entry.Id))...)
	}
	return messages
}

func summaryEntryAttachments(entry *HistoryEntry, source string) []*ModelMessage {
	var messages []*ModelMessage
	for index, message := range entry.Messages {
		var attachments []ContentPart
		for _, part := range message.Parts {
			attachments = append(attachments, summaryNonText(part)...)
		}
		if len(attachments) == 0 {
			continue
		}
		label := fmt.Sprintf("Attached context from %s, message %d, role %s:",
			source, index, message.Role)
		messages = append(messages, &ModelMessage{Role: ChatMessageTypeHuman,
			Parts: append([]ContentPart{TextPart(label)}, attachments...)})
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
