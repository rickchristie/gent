package gent

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckpointComponentRejectsInvalidPrefix(t *testing.T) {
	codecs := NewCodecRegistry(WithCodecCompression(CodecCompressionNone))
	recorded := recordMemory(t, codecs)
	type input struct {
		at          int
		edit        func(*ContextCheckpoint)
		keepReceipt bool
	}
	type expected struct{ detail string }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	alter := func(change func(*SavedCheckpointState)) func(*ContextCheckpoint) {
		return func(ctx *ContextCheckpoint) {
			data := ctx.Extensions["data"]
			change(&data)
			ctx.Extensions["data"] = data
		}
	}
	mismatch := expected{`gent: checkpoint component "data" does not match its prefix`}
	missing := expected{`gent: missing or incompatible checkpoint component "data"`}
	changeID := alter(func(data *SavedCheckpointState) {
		data.Value.Data = json.RawMessage(`"` + strings.Repeat("0", 64) + `"`)
	})
	for _, tc := range []testCase{
		{"changed receipt", input{1, changeID, true}, expected{"gent: batch digest mismatch"}},
		{"unknown hash", input{1, changeID, false}, mismatch},
		{"malformed reference", input{1, alter(func(data *SavedCheckpointState) {
			data.Value.Data = json.RawMessage(`null`)
		}), false}, mismatch},
		{"new declaration", input{1, alter(func(data *SavedCheckpointState) {
			data.Value.DeclaredType = "different"
		}), false}, mismatch},
		{"wrong extension version", input{1, alter(func(data *SavedCheckpointState) {
			data.Version++
		}), false}, missing},
		{"unknown name", input{1, func(ctx *ContextCheckpoint) {
			ctx.Extensions["other"] = ctx.Extensions["data"]
		}, false}, expected{`gent: missing or incompatible checkpoint component "other"`}},
		{"wrong context", input{1, func(ctx *ContextCheckpoint) { ctx.ContextId = "other" }, false},
			expected{`gent: missing prior checkpoint for component "data"`}},
		{"reference at admission", input{0, alter(func(data *SavedCheckpointState) {
			data.Value = EncodedValue{Type: checkpointRefTag, Data: json.RawMessage(`"missing"`)}
		}), false}, expected{`gent: missing prior checkpoint for component "data"`}},
		{"cross namespace", input{6, func(ctx *ContextCheckpoint) {
			ctx.State["data"] = ctx.Extensions["data"].Value
		}, false}, mismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := recorded.live[0].RunId
			state, view := NewRunState(id), NewRunView(id)
			for _, save := range recorded.saves[:tc.input.at] {
				applyRecordedState(t, state, codecs, save.Batch.Document)
				got, err := view.ApplyStoredBatch(save.Batch.Document, &save.Batch.Receipt, codecs)
				require.NoError(t, err)
				require.Equal(t, &ApplyStateResult{Status: ApplyApplied}, got)
			}
			store := recorded.saves[tc.input.at].Batch
			var bad SaveBatch
			require.NoError(t, codecs.Unmarshal(store.Document, &bad))
			tc.input.edit(&bad.Checkpoint.Contexts[0])
			if !tc.input.keepReceipt {
				digest, err := BatchDigest(&bad, codecs)
				require.NoError(t, err)
				bad.BatchId = digest
			}
			document, err := codecs.Marshal(&bad)
			require.NoError(t, err)
			receipt := bad.Receipt()
			before := encodeRunState(t, codecs, state)
			archive, err := codecs.Marshal(view)
			require.NoError(t, err)
			result, err := state.Apply(&bad, codecs)
			require.NoError(t, err)
			want := &ApplyStateResult{Status: ApplyInvalid, Reason: ApplyReasonInvalidData,
				Detail: tc.expected.detail}
			assert.Equal(t, want, result)
			result, err = view.ApplyStoredBatch(document, &receipt, codecs)
			require.NoError(t, err)
			assert.Equal(t, want, result)
			assert.Equal(t, before, encodeRunState(t, codecs, state))
			after, err := codecs.Marshal(view)
			require.NoError(t, err)
			assert.Equal(t, archive, after)
			again, err := codecs.Marshal(&bad)
			require.NoError(t, err)
			assert.Equal(t, document, again)
			applyRecordedState(t, state, codecs, store.Document)
			result, err = view.ApplyStoredBatch(store.Document, &store.Receipt, codecs)
			require.NoError(t, err)
			assert.Equal(t, &ApplyStateResult{Status: ApplyApplied}, result)
		})
	}
}

func TestCheckpointComponentFailedSave(t *testing.T) {
	type input struct{ failCapture, committed bool }
	type expected struct{ count int }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, tc := range []testCase{
		{"capture error", input{true, false}, expected{1}},
		{"storage rejected", input{}, expected{1}},
		{"lost acknowledgment", input{false, true}, expected{2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			codecs := NewCodecRegistry()
			failure := errors.New("interrupted save")
			recorder := &uncertainTurnRecorder{runStateRecorder: &runStateRecorder{
				codecs: codecs, capture: true}, failAt: 2, accepted: tc.input.committed, failure: failure}
			memory := &savedMemory{checkpointMemory: checkpointMemory{memoryBody('A')}}
			if tc.input.failCapture {
				memory.failAt, memory.failure = 2, failure
			}
			loop := &turnTestLoop{next: func(execCtx *ExecutionContext) (*AgentLoopResult, error) {
				return acceptTurnText(execCtx, "OK")
			}}
			runner := NewRunner[string](loop, &Config{Codecs: codecs, Recorder: recorder,
				NewLoopData: func() LoopData { return memory }})
			execCtx, err := runner.NewExecutionContext(t.Context(), "failure")
			require.NoError(t, err)
			defer execCtx.Release()
			answer, result, err := runner.NewTurn(execCtx, NewTask(TextPart("Remember.")))
			require.ErrorIs(t, err, failure)
			assert.Equal(t, "", answer)
			assert.Nil(t, result)
			assert.Equal(t, 2, memory.saves)
			require.Len(t, recorder.batches, tc.expected.count)
			state := NewRunState(execCtx.RunId())
			for _, wire := range recorder.batches {
				applyRecordedState(t, state, codecs, wire)
			}
			assert.Equal(t, encodeRunState(t, codecs, recorder.states[tc.expected.count-1]),
				encodeRunState(t, codecs, state))
			if !tc.input.failCapture {
				var persist *PersistenceError
				require.ErrorAs(t, err, &persist)
				retry := persist.Batch
				fresh := NewCodecRegistry()
				document, err := fresh.Marshal(retry)
				require.NoError(t, err)
				if tc.input.committed {
					assert.Equal(t, recorder.batches[1], document)
				}
				var detached SaveBatch
				require.NoError(t, fresh.Unmarshal(document, &detached))
				assertComponentReference(t, detached.Checkpoint.Contexts[0].Extensions["data"].Value)
				receipt := retry.Receipt()
				status := ApplyApplied
				if tc.input.committed {
					status = ApplyDuplicate
				}
				applied, err := state.ApplyStoredBatch(document, &receipt, fresh)
				require.NoError(t, err)
				assert.Equal(t, &ApplyStateResult{Status: status}, applied)
			}
			recorder.failAt = 0
			restored, err := runner.Restore(t.Context(), state)
			require.NoError(t, err)
			require.Equal(t, RestoreReady, restored.Status, restored.Detail)
			defer restored.Context.Release()
			assert.Equal(t, memoryBody('A'), memory.body)
			answer, result, err = runner.Continue(restored.Context)
			require.NoError(t, err)
			assert.Equal(t, "OK", answer)
			assert.Equal(t, ExecutionFinished, result.Status)
		})
	}
}

func TestCheckpointComponentMatchesAllMetadata(t *testing.T) {
	type input struct {
		length int
		change func(*SavedCheckpointState)
	}
	type expected struct{ reused bool }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, tc := range []testCase{
		{"small", input{127, nil}, expected{}},
		{"boundary", input{128, nil}, expected{true}},
		{"extension type", input{128, func(v *SavedCheckpointState) { v.Type = "next" }}, expected{}},
		{"extension version", input{128, func(v *SavedCheckpointState) { v.Version++ }}, expected{}},
		{"encoded type", input{128, func(v *SavedCheckpointState) { v.Value.Type = "next" }}, expected{}},
		{"encoded version", input{128, func(v *SavedCheckpointState) { v.Value.Version++ }}, expected{}},
		{"declared type", input{128, func(v *SavedCheckpointState) { v.Value.DeclaredType = "next" }},
			expected{}},
		{"one byte", input{128, func(v *SavedCheckpointState) { v.Value.Data[7] = '!' }}, expected{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previous := SavedCheckpointState{Type: "component", Version: 1,
				Value: EncodedValue{Type: checkpointRefTag, Version: 1,
					Data: checkpointPayload(tc.input.length)}}
			current := previous
			current.Value.Data = bytes.Clone(previous.Value.Data)
			if tc.input.change != nil {
				tc.input.change(&current)
			}
			point := func(v SavedCheckpointState) *Checkpoint {
				return &Checkpoint{Contexts: []ContextCheckpoint{{
					ContextId: "root", Extensions: map[string]SavedCheckpointState{"data": v},
				}}}
			}
			got := NewCodecRegistry().repeatedComponents(point(previous), point(current))
			var want map[checkpointSlot]bool
			if tc.expected.reused {
				want = map[checkpointSlot]bool{{name: "data", extension: true}: true}
			}
			assert.Equal(t, want, got)
		})
	}
}

func TestCheckpointComponentLimits(t *testing.T) {
	type input struct {
		body   json.RawMessage
		limits CodecLimits
	}
	type expected struct{ detail string }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, tc := range []testCase{
		{"byte limit", input{checkpointPayload(65536), CodecLimits{MaxExpandedBytes: 32768}},
			expected{"gent: expanded value exceeds 32768 bytes"}},
		{"value limit", input{json.RawMessage("[" + strings.Repeat("0,", 4999) + "0]"),
			CodecLimits{MaxExpandedValues: 4096}}, expected{"gent: expanded value exceeds 4096 values"}},
		{"one long string", input{checkpointPayload(65536), CodecLimits{MaxExpandedValues: 4096}},
			expected{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			codecs := NewCodecRegistry()
			recorder := &componentRecorder{codecs: codecs}
			loop := &turnTestLoop{next: func(execCtx *ExecutionContext) (*AgentLoopResult, error) {
				return acceptTurnText(execCtx, "OK")
			}}
			runner := NewRunner[string](loop, &Config{Codecs: codecs, Recorder: recorder,
				NewLoopData: func() LoopData { return &checkpointMemory{tc.input.body} }})
			execCtx, err := runner.NewExecutionContext(t.Context(), "limits")
			require.NoError(t, err)
			defer execCtx.Release()
			_, _, err = runner.NewTurn(execCtx, NewTask(TextPart("Check limits.")))
			require.NoError(t, err)
			limited := NewCodecRegistry(WithCodecLimits(tc.input.limits))
			first, tail := recorder.saves[0], recorder.saves[1]
			state := NewRunState(execCtx.RunId())
			applyRecordedState(t, state, codecs, first.Batch.Document)
			wire, writeErr := limited.Marshal(recorder.live[1])
			got, err := state.ApplyStoredBatch(tail.Batch.Document, &tail.Batch.Receipt, limited)
			require.NoError(t, err)
			if tc.expected.detail != "" {
				assert.Nil(t, wire)
				assert.EqualError(t, writeErr, tc.expected.detail)
				assert.Equal(t, &ApplyStateResult{Status: ApplyInvalid,
					Reason: ApplyReasonInvalidData, Detail: tc.expected.detail}, got)
				assert.Equal(t, first.Snapshot.Document, encodeRunState(t, codecs, state))
				return
			}
			require.NoError(t, writeErr)
			assert.Equal(t, tail.Batch.Document, wire)
			assert.Equal(t, &ApplyStateResult{Status: ApplyApplied}, got)
			assert.Equal(t, tail.Snapshot.Document, encodeRunState(t, codecs, state))
		})
	}
}

func TestCheckpointComponentLiveCloneCannotMaskMutation(t *testing.T) {
	codecs := NewCodecRegistry()
	recording := recordMemory(t, codecs)
	first, tail := recording.live[0], recording.live[1]
	state := NewRunState(first.RunId)
	applyRecordedState(t, state, codecs, recording.saves[0].Batch.Document)
	copy, err := cloneOwned(codecs, tail)
	require.NoError(t, err)
	copy.Checkpoint.Contexts[0].Extensions["data"].Value.Data[9] = 'Z'
	assert.Equal(t, memoryBody('A'), tail.Checkpoint.Contexts[0].Extensions["data"].Value.Data)
	result, err := state.Apply(copy, codecs)
	require.NoError(t, err)
	assert.Equal(t, &ApplyStateResult{Status: ApplyInvalid, Reason: ApplyReasonInvalidData,
		Detail: "gent: batch digest mismatch"}, result)
	copy.BatchId, err = BatchDigest(copy, codecs)
	require.NoError(t, err)
	result, err = state.Apply(copy, codecs)
	require.NoError(t, err)
	assert.Equal(t, &ApplyStateResult{Status: ApplyInvalid, Reason: ApplyReasonInvalidData,
		Detail: `gent: checkpoint component "data" does not match its prefix`}, result)
	assert.Equal(t, recording.saves[0].Snapshot.Document, encodeRunState(t, codecs, state))
}

type extensionMapCodec struct{}

func (extensionMapCodec) Type() string { return "test.extensions" }
func (extensionMapCodec) Version() int { return 1 }
func (extensionMapCodec) Encode(value any) (json.RawMessage, error) {
	for _, saved := range value.(map[string]SavedCheckpointState) {
		if saved.Value.Version < 1 {
			return nil, errors.New("custom codec received an unresolved value")
		}
	}
	return json.Marshal(value)
}
func (extensionMapCodec) Decode(data json.RawMessage) (any, error) {
	var result map[string]SavedCheckpointState
	err := json.Unmarshal(data, &result)
	return result, err
}

func TestCheckpointComponentCustomContainerCodec(t *testing.T) {
	codecs := NewCodecRegistry()
	require.NoError(t, codecs.Register(map[string]SavedCheckpointState{}, extensionMapCodec{}))
	recording := recordMemory(t, codecs)
	view := NewRunView(recording.live[0].RunId)
	for i, save := range recording.saves {
		value := recording.live[i].Checkpoint.Contexts[0].Extensions
		var batch SaveBatch
		require.NoError(t, codecs.Unmarshal(save.Batch.Document, &batch))
		assert.Equal(t, value, batch.Checkpoint.Contexts[0].Extensions)
		result, err := view.Apply(&batch, codecs)
		require.NoError(t, err)
		require.Equal(t, &ApplyStateResult{Status: ApplyApplied}, result)
		assert.Equal(t, value, view.Checkpoint.Contexts[0].Extensions)
	}
	checkMemoryRecovery(t, recording, 3)
}
