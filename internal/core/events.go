package gent

import (
	"time"
)

// -----------------------------------------------------------------------------
// Termination Reason
// -----------------------------------------------------------------------------

// TerminationReason indicates why execution terminated.
type TerminationReason string

const (
	// TerminationSuccess means the Loop returned LATerminate.
	TerminationSuccess TerminationReason = "success"

	// TerminationRefused means the provider explicitly refused the request.
	TerminationRefused TerminationReason = "refused"

	// TerminationCanceled means NewTurn closed the previous unfinished turn.
	TerminationCanceled TerminationReason = "canceled"

	// TerminationStopped means Stop paused the turn without completing it.
	TerminationStopped TerminationReason = "stopped"

	// TerminationLimitExceeded means a configured limit was
	// exceeded. Inspect ExecutionResult.ExceededLimit for
	// details about which limit was hit.
	TerminationLimitExceeded TerminationReason = "limit_exceeded"
)

// -----------------------------------------------------------------------------
// Execution Result
// -----------------------------------------------------------------------------

// ExecutionStatus distinguishes accepted completion, recoverable pause, and inability to start.
type ExecutionStatus string

const (
	// ExecutionFinished means a completed-turn result was accepted.
	ExecutionFinished ExecutionStatus = "finished"

	// ExecutionPaused means execution stopped with the saved turn still unfinished.
	ExecutionPaused ExecutionStatus = "paused"

	// ExecutionBusy means another call owns execution of this context, including its cleanup.
	ExecutionBusy ExecutionStatus = "busy"

	// ExecutionNoActiveTurn means Continue has no unfinished turn to execute.
	ExecutionNoActiveTurn ExecutionStatus = "no_active_turn"
)

// ExecutionResult is read-only, including every reachable value. Status determines the next
// action. Busy and NoActiveTurn have no termination or output details. Unexpected operation
// failures return an error with no result; they do not create a completed error turn.
type ExecutionResult struct {
	Status            ExecutionStatus
	TurnId            string
	TerminationReason TerminationReason
	// Output contains ordered references to files. The Runner supplies bytes in T when required.
	Output            []ContentPart
	Refusal           *ModelRefusal
	ExceededLimit     *LimitExceeded
	CancellationCause *SavedError
}

// LimitExceeded preserves the effective rule and measured value at a saved pause. Later Runner
// configuration does not change this explanation. Scope selects counter measurement; gauges
// always measure the current turn. Integer counter getters retain exact accounting.
type LimitExceeded struct {
	Limit        *Limit
	MatchedKey   StatKey
	CurrentValue float64
}

// -----------------------------------------------------------------------------
// Event Interface
// -----------------------------------------------------------------------------

// Event is the marker interface for all events in the unified event system.
//
// Events are published via ExecutionContext.PublishXXX() methods and are used for:
//   - Observability: All events are recorded in []Event for debugging
//   - Subscriptions: Subscribers receive events via type-safe interfaces
//   - Stats: Certain events automatically update execution statistics
//   - Limits: Stats updates may trigger limit checks
//
// # Publishing Events
//
// Use the typed PublishXXX methods on ExecutionContext for framework events:
//
//	ctx.PublishBeforeIteration()
//	ctx.PublishAfterModelCall(model, request, response, duration, err)
//
// For custom events, use PublishCommonEvent:
//
//	ctx.PublishCommonEvent("myapp:cache_hit", "Cache lookup succeeded", cacheData)
//
// # Accessing Events
//
//	events := execCtx.Events()
//	for _, event := range events {
//	    switch e := event.(type) {
//	    case *AfterModelCallEvent:
//	        log.Printf("Model %s used %d tokens", e.Model, e.InputTokens)
//	    case *CommonEvent:
//	        log.Printf("Event %s: %s", e.EventName, e.Description)
//	    }
//	}
type Event interface {
	event() // marker method
}

// BaseEvent contains common fields for all events.
// These fields are automatically populated by ExecutionContext when publishing.
//
// When you publish an event via ctx.PublishXXX(), the BaseEvent fields are set:
//   - EventName: Set by the PublishXXX method (e.g., "gent:iteration:before")
//   - Timestamp: Current time
//   - Iteration: Current iteration number (1-indexed, 0 if before first iteration)
//   - Source: Hierarchical display path for the publishing context
//   - ContextId: Opaque identity for the publishing context
type BaseEvent struct {
	// EventSequenceNumber is populated for accepted observation; mutable hooks see zero.
	EventSequenceNumber int `gent:"position"`
	AttemptId           string
	// EventName identifies this event type.
	// Framework events use "gent:" prefix (e.g., "gent:iteration:before").
	// User events should use their own namespace (e.g., "myapp:cache_hit").
	EventName string

	// Timestamp is when this event was published.
	Timestamp time.Time

	// Iteration is the iteration number when this event occurred (1-indexed).
	// 0 indicates the event occurred before the first iteration.
	Iteration int

	// Source is the hierarchical execution path that published this event.
	// It is display-only; use ContextId for correlation keys.
	Source string

	// ContextId is the opaque identity of the context that published this event.
	ContextId string
}

func (BaseEvent) event() {}

func (base *BaseEvent) EventBase() *BaseEvent { return base }

// -----------------------------------------------------------------------------
// Execution Lifecycle Events
// -----------------------------------------------------------------------------

// BeforeExecutionEvent is published once before the first iteration starts.
// Subscribers can use this for initialization tasks.
type BeforeExecutionEvent struct {
	BaseEvent
	Name string
	// Task preserves the admitted input for this turn. An unchanged application message
	// can reuse a much earlier history entry. The task still records its submitted position.
	// Files are references. Initial LoopData remains private in the checkpoint.
	Task *Task
}

// AfterExecutionEvent is published once after execution ends, regardless of how it ended.
// Subscribers can use this for cleanup and final reporting.
type AfterExecutionEvent struct {
	BaseEvent
	Output   []ContentPart
	Refusal  *ModelRefusal
	Duration time.Duration

	// TerminationReason indicates how execution ended.
	TerminationReason TerminationReason

	// Error is the error that caused termination, if any.
	// Nil for successful termination or limit exceeded.
	Error error
}

// -----------------------------------------------------------------------------
// Iteration Lifecycle Events
// -----------------------------------------------------------------------------

// BeforeIterationEvent is published before each iteration.
// This event is read-only evidence. The Loop owns changes to its recoverable LoopData.
type BeforeIterationEvent struct {
	BaseEvent
}

// AfterIterationEvent is published after each iteration completes.
type AfterIterationEvent struct {
	BaseEvent
	Error error

	// Result is the AgentLoopResult returned by the iteration.
	Result *AgentLoopResult

	// Duration is how long this iteration took.
	Duration time.Duration
}

// -----------------------------------------------------------------------------
// Model Call Events
// -----------------------------------------------------------------------------

// BeforeModelCallEvent is published before each model API call.
// Hooks.BeforeModelCall can change Request.Messages before Gent freezes the effective request.
// Appended messages are sent to the model but are not persisted in conversation history.
type BeforeModelCallEvent struct {
	// ToolSearches is private search evidence, never a model message.
	ToolSearches []*ToolSearchTrace
	BaseEvent

	// Model is the model identifier being called.
	Model string

	// Provider is the optional model provider identifier, such as "openai" or "anthropic".
	Provider string

	// Request contains the messages and captured call options to be sent to the model.
	// Hooks.BeforeModelCall can change Request.Messages before Gent freezes the effective request.
	Request *ModelCallRequest

	// ModelCallId identifies this model call across before, stream, and after events.
	ModelCallId string

	// StreamId uniquely identifies the stream for this model call when available.
	StreamId string

	// StreamTopicId groups related model streams. It is not unique.
	StreamTopicId string
}

// AfterModelCallEvent is published after each model API call completes.
// Its provider and model identify the token counters. Response.Info supplies cache reads,
// which are part of InputTokens. A reported response can include usage even on failure.
type AfterModelCallEvent struct {
	BaseEvent

	// Model is the model identifier that was called.
	Model string

	// Provider is the optional model provider identifier, such as "openai" or "anthropic".
	Provider string

	// Request contains the effective messages and call options after Hooks.BeforeModelCall.
	Request *ModelCallRequest

	// Response is the full response from the model.
	Response *ModelCallResponse

	// InputTokens is the number of input/prompt tokens used.
	InputTokens int

	// OutputTokens is the number of output/completion tokens generated.
	OutputTokens int

	// Duration is how long the call took.
	Duration time.Duration

	// Error is any error that occurred (nil if successful).
	Error error

	// ModelCallId identifies this model call across before, stream, and after events.
	ModelCallId string

	// StreamId uniquely identifies the stream for this model call when available.
	StreamId string

	// StreamTopicId groups related model streams. It is not unique.
	StreamTopicId string
}

// -----------------------------------------------------------------------------
// Tool Call Events
// -----------------------------------------------------------------------------

// BeforeToolCallEvent is published before each tool execution.
// Hooks.BeforeToolCall can change Args before Gent freezes the effective input.
// Stats updated: ToolCalls (and per-tool variants).
type BeforeToolCallEvent struct {
	BaseEvent

	// ToolName is the name of the tool being called.
	ToolName string

	// Args contains the arguments for the tool.
	// Hooks.BeforeToolCall can change this input; Subscriber delivery is read-only.
	Args any

	// ToolCallId identifies this tool call across before and after events.
	ToolCallId string
}

// AfterToolCallEvent is published after each tool execution completes.
// Stats updated: ToolCallsErrorTotal, ToolCallsErrorConsecutive (on error).
type AfterToolCallEvent struct {
	BaseEvent

	// ToolName is the name of the tool that was called.
	ToolName string

	// Args contains the arguments that were passed to the tool.
	Args any

	// Output is the output from the tool.
	Output any

	// Duration is how long the call took.
	Duration time.Duration

	// Error is any error that occurred (nil if successful).
	Error error

	// ToolCallId identifies this tool call across before and after events.
	ToolCallId string
}

// -----------------------------------------------------------------------------
// Parse Error Event
// -----------------------------------------------------------------------------

// ParseErrorEvent reports a failure such as duplicate native tool call IDs.
// Invalid argument JSON produces a ToolInvalidArguments reply with separate statistics.
type ParseErrorEvent struct {
	BaseEvent

	// ErrorType categorizes the parse error.
	// See ParseErrorType constants for possible values.
	ErrorType ParseErrorType

	// RawContent is the text supplied by the loop. A tool-only response can have no text.
	RawContent string

	// Error is the parse error that occurred.
	Error error
}

// -----------------------------------------------------------------------------
// Error Event
// -----------------------------------------------------------------------------

// ErrorEvent is published when an error occurs during execution.
type ErrorEvent struct {
	BaseEvent

	// Error is the error that occurred.
	Error error
}

// -----------------------------------------------------------------------------
// Limit Exceeded Event
// -----------------------------------------------------------------------------

// LimitExceededEvent is published when a configured limit is exceeded.
// This event is published at the exact moment the limit is exceeded,
// before context cancellation propagates.
//
// Stats updated: None (this is an observability event only).
type LimitExceededEvent struct {
	BaseEvent

	// Limit is the limit configuration that was exceeded.
	Limit Limit

	// CurrentValue is the value that exceeded the limit.
	// For counters, this is the int value cast to float64.
	// For gauges, this is the float64 value directly.
	CurrentValue float64

	// MatchedKey is the actual key that exceeded the limit.
	// For exact key limits, this equals Limit.Key.
	// For prefix limits, this is the specific key that matched
	// and exceeded.
	MatchedKey StatKey
}

// -----------------------------------------------------------------------------
// Compaction Event
// -----------------------------------------------------------------------------

// CompactionEvent is published after a successful compaction.
// Stats updated: SCCompactions counter is incremented.
type CompactionEvent struct {
	BaseEvent

	// ScratchpadLengthBefore is the number of selected entries
	// before compaction.
	ScratchpadLengthBefore int

	// ScratchpadLengthAfter is the number of selected entries after
	// compaction.
	ScratchpadLengthAfter int

	// Duration is how long the compaction took.
	Duration time.Duration
}

// -----------------------------------------------------------------------------
// Common Event (User-Defined)
// -----------------------------------------------------------------------------

// CommonEvent is for user-defined events.
//
// Use ExecutionContext.PublishCommonEvent() to publish custom events:
//
//	ctx.PublishCommonEvent("myapp:cache_hit", "Cache lookup succeeded", cacheData)
//
// The EventName field in BaseEvent is set from the first argument.
// Use a namespaced format to avoid collisions (e.g., "myapp:event_name").
type CommonEvent struct {
	BaseEvent

	// Description is a human-readable description of what happened.
	Description string

	// Data contains event-specific data. Can be any type.
	Data any
}

// -----------------------------------------------------------------------------
// Structured State Changes
// -----------------------------------------------------------------------------

// StateChangeEvent reports an accepted structured history transition. Context selections reference
// immutable entries, so callers can reconstruct every context revision without text diffs.
type StateChangeEvent struct {
	BaseEvent
	Change HistoryChange
}
