package gent

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunAttachmentsKeepArchiveAndNativeItemOrder(t *testing.T) {
	view := NewRunView("audit")
	file := func(name string) *AttachmentRef {
		return expectedFile(uuid.NewString(), "application/pdf", []byte(name))
	}
	guide, report := file("guide"), file("report")
	left, right := file("left"), file("right")
	exact := expectedFile(uuid.NewString(), "application/json", []byte(`{"value":"exact"}`))
	answer := file("answer")
	native := &ProviderContinuation{
		Provider: "local",
		Items:    []json.RawMessage{nil, json.RawMessage(`{}`), nil},
		FileItems: map[int]*NativeFileItem{
			2: {Exact: exact},
			0: {Files: []*AttachmentRef{left, right},
				Fragments: [][]byte{[]byte(`["`), []byte(`","`), []byte(`"]`)}},
		},
	}
	view.Checkpoint = &Checkpoint{
		Contexts: []ContextCheckpoint{{Instructions: []*ModelMessage{{Parts: []ContentPart{guide}}}}},
		Outcome:  &SavedOutcome{Result: &ExecutionResult{Output: []ContentPart{answer}}},
	}
	view.History.Entries = []*HistoryEntry{{Messages: []*MessageContent{{
		Parts: []ContentPart{report}, Continuation: native,
	}}}}
	view.Activity = []*RecordedEvent{{Payload: &StreamChunk{Content: []ContentPart{report}}}}

	// Keep both occurrences here. The batch index and the test fixture group them by file ID.
	want := []*AttachmentRef{guide, report, left, right, exact, report, answer}
	assert.Equal(t, want, slices.Collect(RunAttachments(view)))
	assert.True(t, view.HasAttachment(left.Id))

	// Each change adds a separate history group. The request, native items, stream and
	// outcome can reference the same files. Keep the first occurrence of each ID.
	change := func(entries ...*HistoryEntry) *RecordedEvent {
		return &RecordedEvent{Payload: &HistoryChange{AppendedEntries: entries}}
	}
	entry := func(ref *AttachmentRef) *HistoryEntry {
		return &HistoryEntry{Messages: []*MessageContent{{Parts: []ContentPart{ref}}}}
	}
	second, third, stream := file("second"), file("third"), file("stream")
	batch := &SaveBatch{RunId: view.RunId, Checkpoint: view.Checkpoint, Events: []*RecordedEvent{
		change(view.History.Entries...), view.Activity[0],
		change(entry(second), entry(third), entry(guide)),
		{Payload: &StreamChunk{Content: []ContentPart{stream, right}}},
	}}
	want = []*AttachmentRef{guide, report, left, right, exact, second, third, stream, answer}
	refs := batch.Attachments()
	require.Equal(t, want, refs)
	for i, ref := range refs {
		require.NotSame(t, want[i], ref)
		*ref = AttachmentRef{}
		refs[i] = nil
	}
	assert.Equal(t, want, batch.Attachments())
}

// Isolate each location. In a complete turn the same file often occurs in the task,
// effective request and history, so a missed event can be hard to detect.
func TestRunViewAttachmentLocations(t *testing.T) {
	const run = "report"
	file := expectedFile(uuid.NewString(), "application/pdf", []byte("report"))
	other := expectedFile(uuid.NewString(), file.MIMEType, []byte("report"))
	parts := []ContentPart{file}
	refusal := &ModelRefusal{Content: parts}
	request := &ModelCallRequest{Messages: []*ModelMessage{{Parts: parts}}}
	native := func(item *NativeFileItem) *ProviderContinuation {
		return &ProviderContinuation{Provider: "test", Items: []json.RawMessage{nil},
			FileItems: map[int]*NativeFileItem{0: item}}
	}
	files := native(&NativeFileItem{Files: []*AttachmentRef{file},
		Fragments: [][]byte{[]byte(`{"file":"`), []byte(`"}`)}})
	exact := native(&NativeFileItem{Exact: file})
	builder := func() *ToolCallRecordBuilder {
		return NewToolCallRecordBuilder("call", "attempt", "search")
	}
	record := func(b *ToolCallRecordBuilder, reply ...ContentPart) *ToolCallRecord {
		t.Helper()
		got, err := b.ModelReply("provider-call", "search", reply...).Build()
		require.NoError(t, err)
		return got
	}
	text := TextPart("Done.")
	reply := record(builder().Execution(&ToolExecutionResponse{Status: ToolExecuted}), file)
	execution := &ToolExecutionResponse{Status: ToolExecuted, Parts: parts}
	done := record(builder().Execution(execution), text)
	check := record(builder().Recovery(&ToolRecoveryResponse{
		Status: ToolRecoveryUnresolved, Parts: parts}), text)
	recovered := record(builder().Recovery(&ToolRecoveryResponse{
		Status: ToolRecoveryCompleted, Execution: execution}), text)
	encoded, err := NewCodecRegistry().Encode(execution)
	require.NoError(t, err)
	rejected := record(builder().CallError().ReturnedResult(&encoded), TextPart("Try again."))
	data, err := DataPart(file)
	require.NoError(t, err)

	type input struct {
		checkpoint *Checkpoint
		message    *MessageContent
		payload    any
	}
	type expected struct {
		found bool
		refs  []*AttachmentRef
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	message := func(parts ...ContentPart) input {
		return input{message: &MessageContent{Parts: parts}}
	}
	event := func(payload any) input { return input{payload: payload} }
	response := func(choice *ContentChoice) input {
		return event(&AfterModelCallEvent{Response: &ModelCallResponse{
			Choices: []*ContentChoice{nil, choice}}})
	}
	tool := func(r *ToolCallRecord) input { return event(&AfterToolCallEvent{Output: r}) }
	saved := &SavedOutcome{Result: &ExecutionResult{Output: parts}}
	denied := &SavedOutcome{Result: &ExecutionResult{Refusal: refusal}}
	found := expected{true, []*AttachmentRef{file}}
	different := expected{false, []*AttachmentRef{other}}
	absent := expected{}
	for _, tc := range []testCase{
		{"instructions", input{checkpoint: &Checkpoint{Contexts: []ContextCheckpoint{
			{Instructions: request.Messages}}}}, found},
		{"previous instructions", event(&BeforeExecutionEvent{
			Task: &Task{Instructions: request.Messages}}), found},
		{"current output", input{checkpoint: &Checkpoint{Outcome: saved}}, found},
		{"prior output", input{checkpoint: &Checkpoint{LastOutcome: saved}}, found},
		{"prior refusal", input{checkpoint: &Checkpoint{LastOutcome: denied}}, found},
		{"cached reply", message(CachedContent{ContentPart: reply.Response()}), found},
		{"native history", input{message: &MessageContent{Continuation: files}}, found},
		{"iteration", event(&AfterIterationEvent{Result: &AgentLoopResult{Result: parts}}), found},
		{"iteration refusal", event(&AfterIterationEvent{Result: &AgentLoopResult{
			Refusal: refusal}}), found},
		{"completion", event(&AfterExecutionEvent{Output: parts}), found},
		{"refusal", event(&AfterExecutionEvent{Refusal: refusal}), found},
		{"effective input", event(&BeforeModelCallEvent{Request: request}), found},
		{"failed call", event(&AfterModelCallEvent{Request: request}), found},
		{"assistant", response(&ContentChoice{Parts: []ContentPart{
			&AssistantContent{Content: parts}}}), found},
		{"provider file", response(&ContentChoice{Continuation: files}), found},
		{"exact provider item", response(&ContentChoice{Continuation: exact}), found},
		{"model refusal", response(&ContentChoice{Completion: ModelCompletion{
			Refusal: refusal}}), found},
		{"tool reply", tool(reply), found},
		{"tool execution", tool(done), found},
		{"recovery report", tool(check), found},
		{"recovered execution", tool(recovered), found},
		{"stream", event(&StreamChunk{Content: parts}), found},
		{"validation steering", event(&OutputValidationEvent{Steering: []ContentPart{
			&CachedContent{ContentPart: file}}}), found},
		{"empty archive", input{}, absent},
		{"same bytes under another ID", message(other), different},
		{"foreign native item", response(&ContentChoice{
			Continuation: native(&NativeFileItem{Exact: other})}), different},
		{"empty ID", message(&AttachmentRef{}), absent},
		{"text and data", message(TextPart(file.Id), data), absent},
		{"application event", event(&CommonEvent{Data: file}), absent},
		{"rejected tool return", tool(rejected), absent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := NewRunView(run)
			view.Checkpoint = tc.input.checkpoint
			batch := &SaveBatch{RunId: run, Checkpoint: tc.input.checkpoint}
			if msg := tc.input.message; msg != nil {
				view.History.Entries = []*HistoryEntry{{Messages: []*MessageContent{msg}}}
				batch.Events = []*RecordedEvent{{RunId: run, Payload: &HistoryChange{
					AppendedEntries: view.History.Entries,
				}}}
			}
			if event := tc.input.payload; event != nil {
				view.Activity = []*RecordedEvent{{RunId: run, Payload: event}}
				batch.Events = view.Activity
			}
			assert.Equal(t, tc.expected.refs, batch.Attachments())
			assert.Equal(t, tc.expected.found, view.HasAttachment(file.Id))
			assert.False(t, view.HasAttachment(uuid.NewString()))
			assert.False(t, view.HasAttachment(""))
		})
	}
}
