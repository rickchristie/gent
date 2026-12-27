package gent

import (
	"errors"
	"fmt"
	"slices"
)

// ToolCallStatus is derived from accepted technical evidence. The application interprets
// the business outcome, including whether an executed operation changed anything.
type ToolCallStatus string

const (
	// ToolCallPending means preparation has no accepted outcome yet.
	ToolCallPending ToolCallStatus = "pending"
	// ToolCallExecuted means the tool supplied an accepted execution result.
	ToolCallExecuted ToolCallStatus = "executed"
	// ToolCallBlocked means the operation was denied.
	ToolCallBlocked ToolCallStatus = "blocked"
	// ToolCallInvalidArguments means input validation rejected the operation.
	ToolCallInvalidArguments ToolCallStatus = "invalid_arguments"
	// ToolCallFailed means the call failed and its external effect can be unknown.
	ToolCallFailed ToolCallStatus = "call_error"
	// ToolCallNotStarted means recovery established that the operation did not start.
	ToolCallNotStarted ToolCallStatus = "not_started"
	// ToolCallUnresolved means recovery could not determine the outcome.
	ToolCallUnresolved ToolCallStatus = "unresolved"
	// ToolCallRecoveryFailed means the recovery check failed.
	ToolCallRecoveryFailed ToolCallStatus = "recovery_error"
)

// ToolCall is a read-only view of one logical operation. Result excludes steering and
// rejected returns. Record holds private evidence and is absent for pending operations.
type ToolCall struct {
	ToolCallId     string
	Name           string
	Status         ToolCallStatus
	RecoveryStatus ToolRecoveryStatus
	Result         []ContentPart
	Record         *ToolCallRecord `json:"-"`
	group          *messageGroup
}

type ToolCalls []*ToolCall

func inspectionCall(record *ToolCallRecord, group *messageGroup) *ToolCall {
	call := &ToolCall{ToolCallId: record.ToolCallID(), Name: record.Name(),
		Record: record, group: group}
	execution := record.Execution()
	switch record.Kind() {
	case ToolResponseCallError:
		call.Status = ToolCallFailed
	case ToolResponseRecoveryError:
		call.Status = ToolCallRecoveryFailed
	case ToolResponseRecovery:
		report := record.Recovery()
		call.RecoveryStatus = report.Status
		execution = report.Execution
		if report.Status == ToolRecoveryUnresolved {
			call.Status = ToolCallUnresolved
		}
		if report.Status == ToolRecoveryNotStarted {
			call.Status = ToolCallNotStarted
		}
	}
	if execution != nil {
		call.Status = ToolCallStatus(execution.Status)
		call.Result = execution.Parts
	}
	return call
}

// ToolCalls joins preparations and reports by Gent identity in first-evidence order.
// It includes calls removed from active history. No tools, file reads or decoders run.
func (v *RunView) ToolCalls() ToolCalls {
	var calls ToolCalls
	positions := map[string]int{}
	for _, event := range v.Activity {
		var call *ToolCall
		switch value := event.Payload.(type) {
		case *BeforeToolCallEvent:
			if _, exists := positions[value.ToolCallId]; exists {
				continue
			}
			call = &ToolCall{ToolCallId: value.ToolCallId, Name: value.ToolName, Status: ToolCallPending}
		case *AfterToolCallEvent:
			record, ok := value.Output.(*ToolCallRecord)
			if !ok || record == nil || record.ToolCallID() != value.ToolCallId {
				continue
			}
			call = inspectionCall(record, nil)
		default:
			continue
		}
		if call.ToolCallId == "" {
			continue
		}
		if i, ok := positions[call.ToolCallId]; ok {
			calls[i] = call
			continue
		}
		positions[call.ToolCallId] = len(calls)
		calls = append(calls, call)
	}
	return calls
}

// ToolCalls uses only records from the supplied selection. Prompt order can change,
// so use original entry order and the order of requests within each exchange.
func (s *CompactionSession) ToolCalls(msgs Messages) ToolCalls {
	var selected Messages
	for _, m := range msgs {
		if s.owns(m) && m.message.Metadata[MMKToolCallRecords] != nil {
			selected = append(selected, m)
		}
	}
	slices.SortFunc(selected, func(a, b *CompactionMessage) int {
		if a.group == b.group {
			return a.index - b.index
		}
		return a.group.entry.Order - b.group.entry.Order
	})
	var calls ToolCalls
	seen := map[string]bool{}
	for _, m := range selected {
		records, _ := m.message.Metadata[MMKToolCallRecords].([]*ToolCallRecord)
		for _, record := range records {
			if record == nil || seen[record.ToolCallID()] {
				continue
			}
			seen[record.ToolCallID()] = true
			calls = append(calls, inspectionCall(record, m.group))
			for _, inner := range record.data.ProgramCalls {
				if inner != nil && !seen[inner.ToolCallID()] {
					seen[inner.ToolCallID()] = true
					calls = append(calls, inspectionCall(inner, m.group))
				}
			}
		}
	}
	return calls
}

// Named selects exact resolved names in original call order. An empty list matches nothing.
func (calls ToolCalls) Named(names ...string) ToolCalls {
	var result ToolCalls
	for _, call := range calls {
		if slices.Contains(names, call.Name) {
			result = append(result, call)
		}
	}
	return result
}

// Last includes pending, blocked and failed attempts. It returns nil for no match.
func (calls ToolCalls) Last() *ToolCall {
	if len(calls) == 0 {
		return nil
	}
	return calls[len(calls)-1]
}

// LastExecuted includes a completed recovery of an executed call. It returns nil if none
// qualify. An earlier result grants no permission to reuse it after a later denial.
func (calls ToolCalls) LastExecuted() *ToolCall {
	for i := len(calls) - 1; i >= 0; i-- {
		if calls[i].Status == ToolCallExecuted {
			return calls[i]
		}
	}
	return nil
}

// ToolInputValue decodes the effective input after validation and Hooks, on demand.
func ToolInputValue[T any](codecs *CodecRegistry, call *ToolCall) (T, error) {
	var zero T
	if call.Record == nil || call.Record.Input() == nil {
		return zero, fmt.Errorf("gent: tool %q call %q has no accepted input", call.Name, call.ToolCallId)
	}
	value, err := codecs.Decode(*call.Record.Input())
	if err != nil {
		return zero, fmt.Errorf("gent: decode input for tool %q call %q: %w",
			call.Name, call.ToolCallId, err)
	}
	input, ok := value.(T)
	if !ok {
		return zero, fmt.Errorf("gent: tool %q input is %T, expected %T", call.Name, value, zero)
	}
	return input, nil
}

// Exchange selects one isolated request and reply. Returning part of a parallel group
// would make the next native request invalid. Returning the whole group could move a write.
func (s *CompactionSession) Exchange(call *ToolCall) (Messages, error) {
	if call == nil || call.group == nil || call.group.session != s || s.closed {
		return nil, errors.New("gent: tool call belongs to another session or archive")
	}
	g := call.group
	if g.protected || len(g.messages) != 2 || call.Record == nil ||
		len(call.Record.data.ProgramCalls) != 0 || !isolatedRequest(g.messages[0], call.Record) ||
		g.messages[1].Role() != ChatMessageTypeTool || len(g.messages[1].Parts()) != 1 {
		return nil, fmt.Errorf("gent: cannot isolate tool call %q from its group", call.ToolCallId)
	}
	records, _ := g.messages[1].message.Metadata[MMKToolCallRecords].([]*ToolCallRecord)
	if len(records) != 1 || records[0] != call.Record || call.ToolCallId != call.Record.ToolCallID() {
		return nil, fmt.Errorf("gent: cannot isolate tool call %q from its group", call.ToolCallId)
	}
	reply, ok := g.messages[1].Parts()[0].(*ModelToolCallResponse)
	if !ok || reply.ToolCallID() != call.Record.Response().ToolCallID() {
		return nil, fmt.Errorf("gent: no matching reply for tool call %q", call.ToolCallId)
	}
	return slices.Clone(g.messages), nil
}

func isolatedRequest(m *CompactionMessage, r *ToolCallRecord) bool {
	if m.Role() != ChatMessageTypeAI || len(m.Parts()) != 1 {
		return false
	}
	switch p := m.Parts()[0].(type) {
	case ModelToolCallRequest:
		return p.ID == r.Response().ToolCallID()
	case *ModelToolCallRequest:
		return p.ID == r.Response().ToolCallID()
	}
	return false
}
