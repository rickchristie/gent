package gent

import (
	"encoding/json"
	"reflect"
	"time"
)

const gentWirePrefix = "github.com/rickchristie/gent/"

// Version 1 of CallOptions included these integers in every receipt, even at zero.
// Keep the original values for replay and inspection. A new call uses version 2.
type retiredCallOptions struct {
	CandidateCount int
	MinLength      int
	MaxLength      int
	N              int
}

// The original fields were peers of the controls that are still available.
type savedCallOptionsV1 struct {
	CallOptions
	retiredCallOptions
}

func (r *valueEncoder) addOriginalOptions(
	fields map[string]encodingValue, original *retiredCallOptions, depth int,
) error {
	options := reflect.ValueOf(*original)
	for i := range options.NumField() {
		field := options.Type().Field(i)
		value, err := r.encodeExpected(options.Field(i), depth+1, field.Type)
		if err != nil {
			return err
		}
		value.DeclaredType = r.declaredFieldType(field.Type)
		fields[field.Name] = value
	}
	return nil
}

// A v6 application could save the old section as a standalone value or inside a record.
// Keep its original field declarations and wire name for decoding and receipt checks.
type savedSection struct {
	Name     string
	Content  string
	Children []savedSection
}

// These names belong to the saved format. Moving a Go implementation or changing a standard
// library alias must leave its wire identity intact. Add a binding here for each new Gent type.
// Types with private state receive their specific codecs after the base registry is built.
var builtinWireNames = map[reflect.Type]string{
	reflect.TypeFor[taskSource]():                gentWirePrefix + "TaskSource",
	reflect.TypeFor[summaryCoverage]():           gentWirePrefix + "SummaryCoverage",
	reflect.TypeFor[bool]():                      "/bool",
	reflect.TypeFor[float32]():                   "/float32",
	reflect.TypeFor[float64]():                   "/float64",
	reflect.TypeFor[int]():                       "/int",
	reflect.TypeFor[int16]():                     "/int16",
	reflect.TypeFor[int32]():                     "/int32",
	reflect.TypeFor[int64]():                     "/int64",
	reflect.TypeFor[int8]():                      "/int8",
	reflect.TypeFor[string]():                    "/string",
	reflect.TypeFor[uint]():                      "/uint",
	reflect.TypeFor[uint16]():                    "/uint16",
	reflect.TypeFor[uint32]():                    "/uint32",
	reflect.TypeFor[uint64]():                    "/uint64",
	reflect.TypeFor[uint8]():                     "/uint8",
	reflect.TypeFor[json.Number]():               "encoding/json/Number",
	reflect.TypeFor[json.RawMessage]():           rawJSONWireName,
	reflect.TypeFor[AfterExecutionEvent]():       gentWirePrefix + "AfterExecutionEvent",
	reflect.TypeFor[AfterIterationEvent]():       gentWirePrefix + "AfterIterationEvent",
	reflect.TypeFor[AfterModelCallEvent]():       gentWirePrefix + "AfterModelCallEvent",
	reflect.TypeFor[AfterToolCallEvent]():        gentWirePrefix + "AfterToolCallEvent",
	reflect.TypeFor[AgentLoopResult]():           gentWirePrefix + "AgentLoopResult",
	reflect.TypeFor[AssistantContent]():          gentWirePrefix + "AssistantContent",
	reflect.TypeFor[AssistantContentType]():      gentWirePrefix + "AssistantContentType",
	reflect.TypeFor[AttachmentRef]():             gentWirePrefix + "AttachmentRef",
	reflect.TypeFor[BaseEvent]():                 gentWirePrefix + "BaseEvent",
	reflect.TypeFor[BeforeExecutionEvent]():      gentWirePrefix + "BeforeExecutionEvent",
	reflect.TypeFor[BeforeIterationEvent]():      gentWirePrefix + "BeforeIterationEvent",
	reflect.TypeFor[BeforeModelCallEvent]():      gentWirePrefix + "BeforeModelCallEvent",
	reflect.TypeFor[BeforeToolCallEvent]():       gentWirePrefix + "BeforeToolCallEvent",
	reflect.TypeFor[BinaryContent]():             gentWirePrefix + "BinaryContent",
	reflect.TypeFor[CacheControl]():              gentWirePrefix + "CacheControl",
	reflect.TypeFor[CachedContent]():             gentWirePrefix + "CachedContent",
	reflect.TypeFor[CallOptions]():               gentWirePrefix + "CallOptions",
	reflect.TypeFor[ChatMessageType]():           gentWirePrefix + "ChatMessageType",
	reflect.TypeFor[Checkpoint]():                gentWirePrefix + "Checkpoint",
	reflect.TypeFor[CommonEvent]():               gentWirePrefix + "CommonEvent",
	reflect.TypeFor[CompactionEvent]():           gentWirePrefix + "CompactionEvent",
	reflect.TypeFor[CompactionRecord]():          gentWirePrefix + "CompactionRecord",
	reflect.TypeFor[ContentChoice]():             gentWirePrefix + "ContentChoice",
	reflect.TypeFor[ContentSource]():             gentWirePrefix + "ContentSource",
	reflect.TypeFor[ContextChangeKind]():         gentWirePrefix + "ContextChangeKind",
	reflect.TypeFor[ContextCheckpoint]():         gentWirePrefix + "ContextCheckpoint",
	reflect.TypeFor[ContextRuntime]():            gentWirePrefix + "ContextRuntime",
	reflect.TypeFor[ContextSelection]():          gentWirePrefix + "ContextSelection",
	reflect.TypeFor[DataContent]():               gentWirePrefix + "DataContent",
	reflect.TypeFor[EncodedValue]():              gentWirePrefix + "EncodedValue",
	reflect.TypeFor[EntryId]():                   gentWirePrefix + "EntryId",
	reflect.TypeFor[ErrorEvent]():                gentWirePrefix + "ErrorEvent",
	reflect.TypeFor[ExecutionPhase]():            gentWirePrefix + "ExecutionPhase",
	reflect.TypeFor[ExecutionResult]():           gentWirePrefix + "ExecutionResult",
	reflect.TypeFor[ExecutionStatus]():           gentWirePrefix + "ExecutionStatus",
	reflect.TypeFor[savedSection]():              gentWirePrefix + "FormattedSection",
	reflect.TypeFor[FunctionCall]():              gentWirePrefix + "FunctionCall",
	reflect.TypeFor[FunctionDefinition]():        gentWirePrefix + "FunctionDefinition",
	reflect.TypeFor[FunctionReference]():         gentWirePrefix + "FunctionReference",
	reflect.TypeFor[GenerationInfo]():            gentWirePrefix + "GenerationInfo",
	reflect.TypeFor[HistoryChange]():             gentWirePrefix + "HistoryChange",
	reflect.TypeFor[HistoryEntry]():              gentWirePrefix + "HistoryEntry",
	reflect.TypeFor[HistoryEntryKind]():          gentWirePrefix + "HistoryEntryKind",
	reflect.TypeFor[HistoryRevision]():           gentWirePrefix + "HistoryRevision",
	reflect.TypeFor[HistorySnapshot]():           gentWirePrefix + "HistorySnapshot",
	reflect.TypeFor[HistoryUpdate]():             gentWirePrefix + "HistoryUpdate",
	reflect.TypeFor[ImageURLContent]():           gentWirePrefix + "ImageURLContent",
	reflect.TypeFor[Limit]():                     gentWirePrefix + "Limit",
	reflect.TypeFor[LimitExceeded]():             gentWirePrefix + "LimitExceeded",
	reflect.TypeFor[LimitExceededEvent]():        gentWirePrefix + "LimitExceededEvent",
	reflect.TypeFor[LimitScope]():                gentWirePrefix + "LimitScope",
	reflect.TypeFor[LimitType]():                 gentWirePrefix + "LimitType",
	reflect.TypeFor[LoopAction]():                gentWirePrefix + "LoopAction",
	reflect.TypeFor[MessageContent]():            gentWirePrefix + "MessageContent",
	reflect.TypeFor[MessageContentMetadataKey](): gentWirePrefix + "MessageContentMetadataKey",
	reflect.TypeFor[ModelCallRequest]():          gentWirePrefix + "ModelCallRequest",
	reflect.TypeFor[ModelCallResponse]():         gentWirePrefix + "ModelCallResponse",
	reflect.TypeFor[ModelCompletion]():           gentWirePrefix + "ModelCompletion",
	reflect.TypeFor[ModelMessage]():              gentWirePrefix + "ModelMessage",
	reflect.TypeFor[ModelRefusal]():              gentWirePrefix + "ModelRefusal",
	reflect.TypeFor[ModelStatus]():               gentWirePrefix + "ModelStatus",
	reflect.TypeFor[ModelToolCallRequest]():      gentWirePrefix + "ModelToolCallRequest",
	reflect.TypeFor[ModelToolCallResponse]():     gentWirePrefix + "ModelToolCallResponse",
	reflect.TypeFor[NativeFileItem]():            gentWirePrefix + "NativeFileItem",
	reflect.TypeFor[OutputValidationEvent]():     gentWirePrefix + "OutputValidationEvent",
	reflect.TypeFor[OutputValidationStage]():     gentWirePrefix + "OutputValidationStage",
	reflect.TypeFor[PTCIntegerMode]():            gentWirePrefix + "PTCIntegerMode",
	reflect.TypeFor[ParseErrorEvent]():           gentWirePrefix + "ParseErrorEvent",
	reflect.TypeFor[ParseErrorType]():            gentWirePrefix + "ParseErrorType",
	reflect.TypeFor[PlannedToolCall]():           gentWirePrefix + "PlannedToolCall",
	reflect.TypeFor[ProviderContinuation]():      gentWirePrefix + "ProviderContinuation",
	reflect.TypeFor[RecordMetadataKey]():         gentWirePrefix + "RecordMetadataKey",
	reflect.TypeFor[RecordOrigin]():              gentWirePrefix + "RecordOrigin",
	reflect.TypeFor[RecordedEvent]():             gentWirePrefix + "RecordedEvent",
	reflect.TypeFor[RunView]():                   gentWirePrefix + "RunView",
	reflect.TypeFor[RuntimeState]():              gentWirePrefix + "RuntimeState",
	reflect.TypeFor[SaveBatch]():                 gentWirePrefix + "SaveBatch",
	reflect.TypeFor[SavedCheckpointState]():      gentWirePrefix + "SavedCheckpointState",
	reflect.TypeFor[SavedOutcome]():              gentWirePrefix + "SavedOutcome",
	reflect.TypeFor[SavedToolCall]():             gentWirePrefix + "SavedToolCall",
	reflect.TypeFor[StatKey]():                   gentWirePrefix + "StatKey",
	reflect.TypeFor[StateValue]():                gentWirePrefix + "StateValue",
	reflect.TypeFor[SteeringMessages]():          gentWirePrefix + "SteeringMessages",
	reflect.TypeFor[StreamChunk]():               gentWirePrefix + "StreamChunk",
	reflect.TypeFor[Task]():                      gentWirePrefix + "Task",
	reflect.TypeFor[TerminationReason]():         gentWirePrefix + "TerminationReason",
	reflect.TypeFor[TextContent]():               gentWirePrefix + "TextContent",
	reflect.TypeFor[ThinkingConfig]():            gentWirePrefix + "ThinkingConfig",
	reflect.TypeFor[ThinkingMode]():              gentWirePrefix + "ThinkingMode",
	reflect.TypeFor[ToolCallRecord]():            gentWirePrefix + "ToolCallRecord",
	reflect.TypeFor[ToolChoice]():                gentWirePrefix + "ToolChoice",
	reflect.TypeFor[ToolDefinition]():            gentWirePrefix + "ToolDefinition",
	reflect.TypeFor[ToolExecutionResponse]():     gentWirePrefix + "ToolExecutionResponse",
	reflect.TypeFor[ToolPlan]():                  gentWirePrefix + "ToolPlan",
	reflect.TypeFor[ToolRecoveryResponse]():      gentWirePrefix + "ToolRecoveryResponse",
	reflect.TypeFor[ToolRecoveryStatus]():        gentWirePrefix + "ToolRecoveryStatus",
	reflect.TypeFor[ToolResponseKind]():          gentWirePrefix + "ToolResponseKind",
	reflect.TypeFor[ToolSearchTrace]():           gentWirePrefix + "ToolSearchTrace",
	reflect.TypeFor[ToolStatus]():                gentWirePrefix + "ToolStatus",
	reflect.TypeFor[attachmentOutput]():          gentWirePrefix + "attachmentOutput",
	reflect.TypeFor[historySource]():             gentWirePrefix + "historySource",
	reflect.TypeFor[modelToolResponseData]():     gentWirePrefix + "modelToolResponseData",
	reflect.TypeFor[runStateData]():              gentWirePrefix + "runStateData",
	reflect.TypeFor[runViewData]():               gentWirePrefix + "runViewData",
	reflect.TypeFor[toolCallRecordData]():        gentWirePrefix + "toolCallRecordData",
	reflect.TypeFor[time.Duration]():             "time/Duration",
	reflect.TypeFor[time.Time]():                 "time/Time",
}
