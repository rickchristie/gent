package gent

import (
	"fmt"
	"sort"
	"strings"
)

// A task can contain prior conversation, including complete native call/reply groups. Its
// messages are not tool-return content. Validate their roles and correlations without changing
// assistant classification or opaque provider evidence; adapters validate native details later.
func validateTaskConversation(messages []*ModelMessage) error {
	pending := map[string]string{}
	seen := map[string]bool{}
	for i, message := range messages {
		if message.Role == ChatMessageTypeTool && len(message.Parts) == 0 {
			return fmt.Errorf("Messages[%d]: tool message requires a correlated tool response", i)
		}
		if message.Role == ChatMessageTypeHuman && len(pending) != 0 {
			return fmt.Errorf("Messages[%d]: user input interrupts unanswered tool calls: %s",
				i, taskCallIds(pending))
		}
		for _, part := range message.Parts {
			if err := validateTaskPart(message.Role, part, pending, seen); err != nil {
				return fmt.Errorf("Messages[%d]: %w", i, err)
			}
		}
	}
	if len(pending) != 0 {
		return fmt.Errorf("Task.Messages has unanswered tool calls: %s", taskCallIds(pending))
	}
	return nil
}

func validateTaskPart(role ChatMessageType, part ContentPart, pending map[string]string,
	seen map[string]bool,
) error {
	if nilContentPart(part) {
		return fmt.Errorf("content part is nil")
	}
	switch part := part.(type) {
	case *AssistantContent:
		if role != ChatMessageTypeAI {
			return fmt.Errorf("assistant content requires an assistant message")
		}
		return validateAssistantItem(part, false)
	case ModelToolCallRequest:
		return validateTaskCall(role, &part, pending, seen)
	case *ModelToolCallRequest:
		return validateTaskCall(role, part, pending, seen)
	case *ModelToolCallResponse:
		if role != ChatMessageTypeTool {
			return fmt.Errorf("tool response requires a tool message")
		}
		name, exists := pending[part.ToolCallID()]
		if !exists {
			return fmt.Errorf("tool response %q has no preceding request", part.ToolCallID())
		}
		if name != part.Name() {
			return fmt.Errorf("tool response %q names %q, expected %q",
				part.ToolCallID(), part.Name(), name)
		}
		if err := ValidateContentParts(part.Parts()); err != nil {
			return err
		}
		delete(pending, part.ToolCallID())
		return nil
	default:
		if role == ChatMessageTypeTool {
			return fmt.Errorf("tool message requires a correlated tool response")
		}
		return ValidateContentParts([]ContentPart{part})
	}
}

func validateTaskCall(role ChatMessageType, call *ModelToolCallRequest, pending map[string]string,
	seen map[string]bool,
) error {
	if role != ChatMessageTypeAI {
		return fmt.Errorf("tool request requires an assistant message")
	}
	if call.ID == "" || call.FunctionCall == nil || call.FunctionCall.Name == "" {
		return fmt.Errorf("tool request requires a call ID and function name")
	}
	if seen[call.ID] {
		return fmt.Errorf("duplicate tool request %q", call.ID)
	}
	seen[call.ID] = true
	pending[call.ID] = call.FunctionCall.Name
	return nil
}

func taskCallIds(pending map[string]string) string {
	ids := make([]string, 0, len(pending))
	for id := range pending {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return strings.Join(ids, ", ")
}

// Validation has proved that calls have complete replies. Keep each group in one record so
// record-based compaction cannot retain a reply after removing its request. User input keeps its
// own saved origin and does not become eligible for retention merely because another role has text.
func (execCtx *ExecutionContext) appendTaskRecords(messages []*ModelMessage) error {
	var entry *HistoryEntry
	pending := 0
	for _, message := range messages {
		if entry == nil {
			entry = &HistoryEntry{Origin: RecordOriginal}
			entry.SetMetadata(taskSourceKey, taskSource{TurnId: execCtx.TurnId(), Key: message.ContextKey})
			if message.ContextKey != "" {
				entry.Origin = RecordSystemInjected
			} else if message.Role == ChatMessageTypeHuman {
				entry.Origin = RecordUserInput
			}
		}
		entry.Messages = append(entry.Messages, &MessageContent{Role: message.Role,
			Parts: message.Parts, Continuation: message.Continuation})
		for _, part := range message.Parts {
			switch part.(type) {
			case ModelToolCallRequest, *ModelToolCallRequest:
				pending++
			case *ModelToolCallResponse:
				pending--
			}
		}
		if pending == 0 {
			if err := execCtx.appendTaskGroup(entry); err != nil {
				return err
			}
			entry = nil
		}
	}
	return nil
}

// A superseding block removes the old block from the selection only. The archive still
// has both, and the new position follows the order supplied by the new task.
func (execCtx *ExecutionContext) appendTaskGroup(entry *HistoryEntry) error {
	key := taskOrigin(entry).Key
	if key == "" {
		return execCtx.AppendRecord(entry, true)
	}
	current, err := execCtx.NewHistoryEntry(entry)
	if err != nil {
		return err
	}
	draft := execCtx.ContextDraft()
	active := draft.Active[:0]
	execCtx.run.mu.RLock()
	for _, id := range draft.Active {
		previous, found := execCtx.run.working.Entry(id)
		if found && taskOrigin(previous).Key == key {
			current.Replaces = append(current.Replaces, id)
			continue
		}
		active = append(active, id)
	}
	execCtx.run.mu.RUnlock()
	return execCtx.UpdateHistory(HistoryUpdate{ExpectedDraftRevision: draft.Revision,
		AppendedEntries: []*HistoryEntry{current}, Active: append(active, current.Id),
		Reason: ContextReplace})
}
