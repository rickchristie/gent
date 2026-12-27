package gent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type componentRecorder struct {
	codecs *CodecRegistry
	live   []*SaveBatch
	saves  []*PreparedSave
}

func (r *componentRecorder) Save(_ context.Context, batch *SaveBatch,
	capture func() (*RunState, error),
) error {
	save, err := r.codecs.PrepareSave(batch, capture, 1)
	if err != nil {
		return err
	}
	r.live = append(r.live, batch)
	r.saves = append(r.saves, save)
	return nil
}

type savedMemory struct {
	checkpointMemory
	saves   int
	failAt  int
	failure error
}

func (m *savedMemory) SaveCheckpointState() (*EncodedValue, error) {
	m.saves++
	if m.saves == m.failAt {
		return nil, m.failure
	}
	return m.checkpointMemory.SaveCheckpointState()
}

func memoryBody(mark byte) json.RawMessage {
	// An opaque field can itself look like a reference. Keep the number above 2^53 exact.
	data := fmt.Sprintf(`{"mark":"%c","id":9007199254740993,"value":%s,"opaque":`+
		`{"type":"[checkpoint-ref]","version":0,"data":"anything"}}`, mark, checkpointPayload(10240))
	return json.RawMessage(data)
}

func recordMemory(t *testing.T, codecs *CodecRegistry) *componentRecorder {
	t.Helper()
	recorder := &componentRecorder{codecs: codecs}
	memory := &savedMemory{checkpointMemory: checkpointMemory{memoryBody('A')}}
	loop := &turnTestLoop{next: func(execCtx *ExecutionContext) (*AgentLoopResult, error) {
		// "data" is also the LoopData extension name. Changes in either namespace must be
		// independent. Reintroducing a removed value needs a definition in the new batch.
		for i, step := range []byte{'A', 'B', 'B', 'A'} {
			copy(memory.body, memoryBody(step))
			if i == 2 {
				execCtx.ClearCheckpointState("data")
			} else if err := execCtx.SetCheckpointState("data", strings.Repeat("item", 512)); err != nil {
				return nil, err
			}
			if err := execCtx.CommitCheckpoint(PhaseDecisionReady); err != nil {
				return nil, err
			}
		}
		execCtx.Stop()
		return &AgentLoopResult{Action: LAContinue}, nil
	}}
	runner := NewRunner[string](loop, &Config{Codecs: codecs, Recorder: recorder,
		NewLoopData: func() LoopData { return memory }})
	execCtx, err := runner.NewExecutionContext(t.Context(), "memory")
	require.NoError(t, err)
	defer execCtx.Release()
	answer, result, err := runner.NewTurn(execCtx, NewTask(TextPart("Remember.")))
	require.NoError(t, err)
	assert.Equal(t, "", answer)
	assert.Equal(t, &ExecutionResult{Status: ExecutionPaused, TurnId: execCtx.TurnId(),
		TerminationReason: TerminationStopped}, result)
	require.Len(t, recorder.saves, 7)
	assert.Equal(t, len(recorder.saves), memory.saves)
	clear(memory.body)
	return recorder
}

func TestCheckpointComponentArchive(t *testing.T) {
	type input struct {
		compression CodecCompression
		maxEncoded  int
	}
	type expected struct {
		marks  string
		inline []bool
		named  []bool
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	want := expected{"AAABBAA", []bool{true, false, false, true, false, true, false},
		[]bool{false, false, true, false, false, true, false}}
	for _, tc := range []testCase{
		{"plain", input{CodecCompressionNone, 0}, want},
		{"snappy and bounded clone", input{CodecCompressionSnappy, 1 << 20}, want},
	} {
		t.Run(tc.name, func(t *testing.T) {
			codecs := NewCodecRegistry(WithCodecCompression(tc.input.compression),
				WithCodecLimits(CodecLimits{MaxEncodedBytes: tc.input.maxEncoded}))
			recorder := recordMemory(t, codecs)
			id := recorder.live[0].RunId
			view, state := NewRunView(id), NewRunState(id)
			liveView := NewRunView(id)
			named, err := codecs.Encode(strings.Repeat("item", 512))
			require.NoError(t, err)
			for i, save := range recorder.saves {
				live := recorder.live[i]
				want := EncodedValue{Type: "test.memory", Version: 1, Data: memoryBody(tc.expected.marks[i])}
				original := live.Checkpoint.Contexts[0]
				assert.Equal(t, want, original.Extensions["data"].Value)
				assert.Equal(t, live.Receipt(), save.Batch.Receipt)
				var detached SaveBatch
				require.NoError(t, codecs.Unmarshal(save.Batch.Document, &detached))
				part := detached.Checkpoint.Contexts[0]
				if tc.expected.inline[i] {
					assert.Equal(t, want, part.Extensions["data"].Value)
				} else {
					assertComponentReference(t, part.Extensions["data"].Value)
					// Hold the rest of the batch fixed, including any newly added named state.
					full, err := cloneOwned(codecs, &detached)
					require.NoError(t, err)
					full.Checkpoint.Contexts[0].Extensions["data"] = original.Extensions["data"]
					full.BatchId, err = BatchDigest(full, codecs)
					require.NoError(t, err)
					wire, err := codecs.Marshal(full)
					require.NoError(t, err)
					assert.Less(t, len(save.Batch.Document), len(wire))
				}
				switch {
				case tc.expected.named[i]:
					assert.Equal(t, named, part.State["data"])
				case i == 3 || i == 6:
					assertComponentReference(t, part.State["data"])
				default:
					assert.Empty(t, part.State)
				}
				if tc.input.compression == CodecCompressionNone {
					count := 0
					if tc.expected.inline[i] {
						count = 1
					}
					assert.Equal(t, count, bytes.Count(save.Batch.Document, want.Data))
					assert.Equal(t, 1, bytes.Count(save.Snapshot.Document, want.Data))
				}
				// Both forms must survive a late re-encode, including clones in containers.
				copies, err := codecs.Clone([]*SaveBatch{live, &detached})
				require.NoError(t, err)
				for _, batch := range copies.([]*SaveBatch) {
					digest, err := BatchDigest(batch, codecs)
					require.NoError(t, err)
					assert.Equal(t, live.BatchId, digest)
					document, err := codecs.Marshal(batch)
					require.NoError(t, err)
					assert.Equal(t, save.Batch.Document, document)
					document, err = codecs.Marshal(*batch)
					require.NoError(t, err)
					var byValue SaveBatch
					require.NoError(t, codecs.Unmarshal(document, &byValue))
					assert.Equal(t, detached, byValue)
				}
				result, err := liveView.Apply(copies.([]*SaveBatch)[0], codecs)
				require.NoError(t, err)
				require.Equal(t, &ApplyStateResult{Status: ApplyApplied}, result)
				applyRecordedState(t, state, codecs, save.Batch.Document)
				result, err = view.ApplyStoredBatch(save.Batch.Document, &save.Batch.Receipt, codecs)
				require.NoError(t, err)
				require.Equal(t, &ApplyStateResult{Status: ApplyApplied}, result)
				// Time values lose their process-local monotonic clock when saved.
				expectedPoint, err := cloneOwned(codecs, live.Checkpoint)
				require.NoError(t, err)
				assert.Equal(t, expectedPoint, view.Checkpoint)
				assert.Equal(t, view.Checkpoint, liveView.Checkpoint)
				assert.Equal(t, save.Snapshot.Document, encodeRunState(t, codecs, state))
				assert.Equal(t, save.Snapshot.EventNumber, state.LastAppliedEventSequenceNumber())
				wire, err := codecs.Marshal(view)
				require.NoError(t, err)
				var reloaded RunView
				require.NoError(t, codecs.Unmarshal(wire, &reloaded))
				assert.Equal(t, view.Checkpoint, reloaded.Checkpoint)
				view = &reloaded
			}
			for _, save := range recorder.saves {
				result, err := view.ApplyStoredBatch(save.Batch.Document, &save.Batch.Receipt, codecs)
				require.NoError(t, err)
				assert.Equal(t, &ApplyStateResult{Status: ApplyDuplicate}, result)
			}
			for start := 0; start <= len(recorder.saves); start++ {
				checkMemoryRecovery(t, recorder, start)
			}
		})
	}
}

func assertComponentReference(t *testing.T, value EncodedValue) {
	t.Helper()
	var id string
	require.NoError(t, json.Unmarshal(value.Data, &id))
	assert.True(t, validContentID(id))
	assert.Equal(t, EncodedValue{Type: "[checkpoint-ref]",
		Data: json.RawMessage(`"` + id + `"`)}, value)
}

func checkMemoryRecovery(t *testing.T, recorder *componentRecorder, start int) {
	t.Helper()
	codecs := recorder.codecs
	state := NewRunState(recorder.live[0].RunId)
	if start > 0 {
		loaded, err := codecs.UnmarshalRunState(recorder.saves[start-1].Snapshot.Document)
		require.NoError(t, err)
		require.Equal(t, RunStateReady, loaded.Status, loaded.Detail)
		state = loaded.State
	}
	for _, save := range recorder.saves[start:] {
		result, err := state.ApplyStoredBatch(save.Batch.Document, &save.Batch.Receipt, codecs)
		require.NoError(t, err)
		require.Equal(t, &ApplyStateResult{Status: ApplyApplied}, result)
	}
	last := recorder.saves[len(recorder.saves)-1]
	assert.Equal(t, last.Snapshot.Document, encodeRunState(t, codecs, state))
	loop := &turnTestLoop{next: func(execCtx *ExecutionContext) (*AgentLoopResult, error) {
		assert.Equal(t, memoryBody('A'), execCtx.Data().(*checkpointMemory).body)
		data, ok, err := execCtx.CheckpointState("data")
		if err != nil {
			return nil, err
		}
		assert.True(t, ok)
		assert.Equal(t, strings.Repeat("item", 512), data)
		return acceptTurnText(execCtx, "Done")
	}}
	runner := NewRunner[string](loop, &Config{Codecs: codecs,
		NewLoopData: func() LoopData { return &checkpointMemory{} }})
	restored, err := runner.Restore(t.Context(), state)
	require.NoError(t, err)
	require.Equal(t, RestoreReady, restored.Status, restored.Detail)
	defer restored.Context.Release()
	answer, result, err := runner.Continue(restored.Context)
	require.NoError(t, err)
	assert.Equal(t, "Done", answer)
	assert.Equal(t, &ExecutionResult{Status: ExecutionFinished, TurnId: restored.Context.TurnId(),
		TerminationReason: TerminationSuccess, Output: []ContentPart{TextPart("Done")}}, result)
}

type savedMessage struct{ Part TextContent }

// The worker knows this record layout. An archive-only reader can verify the same batches
// without registering the record and sees the wire text ID inside its opaque value.
func TestCheckpointComponentWithTypedText(t *testing.T) {
	writer := NewCodecRegistry()
	require.NoError(t, writer.RegisterType("test.savedMessage", 1, savedMessage{}))
	recorder := &componentRecorder{codecs: writer}
	message := savedMessage{Part: TextContent{Text: strings.Repeat("message & data ", 256)}}
	loop := &turnTestLoop{next: func(execCtx *ExecutionContext) (*AgentLoopResult, error) {
		if err := execCtx.SetCheckpointState("message", message); err != nil {
			return nil, err
		}
		if err := execCtx.CommitCheckpoint(PhaseDecisionReady); err != nil {
			return nil, err
		}
		return acceptTurnText(execCtx, "Done")
	}}
	runner := NewRunner[string](loop, &Config{Codecs: writer, Recorder: recorder})
	execCtx, err := runner.NewExecutionContext(t.Context(), "message")
	require.NoError(t, err)
	defer execCtx.Release()
	// As in a ReAct frame, this text also occurs outside the opaque component. That lets
	// the archive reader account for its definition without knowing the record layout.
	_, _, err = runner.NewTurn(execCtx, NewTask(message.Part))
	require.NoError(t, err)
	require.Len(t, recorder.saves, 4)
	encoded := recorder.live[2].Checkpoint.Contexts[0].State["message"]
	var definition, tail SaveBatch
	reader := NewCodecRegistry()
	require.NoError(t, reader.Unmarshal(recorder.saves[2].Batch.Document, &definition))
	require.NoError(t, reader.Unmarshal(recorder.saves[3].Batch.Document, &tail))
	assertComponentReference(t, tail.Checkpoint.Contexts[0].State["message"])
	opaque := definition.Checkpoint.Contexts[0].State["message"]
	require.NotEqual(t, encoded, opaque)
	type input struct{ codecs *CodecRegistry }
	type expected struct{ value EncodedValue }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, tc := range []testCase{
		{"worker", input{writer}, expected{encoded}},
		{"archive only", input{reader}, expected{opaque}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			codecs := tc.input.codecs
			view := NewRunView(execCtx.RunId())
			state := NewRunState(execCtx.RunId())
			for _, save := range recorder.saves {
				applyRecordedState(t, state, codecs, save.Batch.Document)
				result, err := view.ApplyStoredBatch(save.Batch.Document, &save.Batch.Receipt, codecs)
				require.NoError(t, err)
				require.Equal(t, &ApplyStateResult{Status: ApplyApplied}, result)
			}
			assert.Equal(t, tc.expected.value, view.Checkpoint.Contexts[0].State["message"])
			assert.Equal(t, tc.expected.value, state.data.Checkpoint.Contexts[0].State["message"])
		})
	}
	loaded, err := writer.UnmarshalRunState(recorder.saves[3].Snapshot.Document)
	require.NoError(t, err)
	require.Equal(t, RunStateReady, loaded.Status, loaded.Detail)
	handle, err := runner.Restore(t.Context(), loaded.State)
	require.NoError(t, err)
	require.Equal(t, RestoreReady, handle.Status, handle.Detail)
	defer handle.Context.Release()
	got, ok, err := handle.Context.CheckpointState("message")
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, message, got)
}
