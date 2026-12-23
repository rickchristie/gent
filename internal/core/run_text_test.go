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

func TestRunTextTailRequiresItsAcceptedDefinition(t *testing.T) {
	codecs := NewCodecRegistry(WithCodecCompression(CodecCompressionNone))
	run, batches := recordedStateFixture(t, 2, codecs, nil)
	state := NewRunState(run)
	applyRecordedState(t, state, codecs, batches[0])
	before := encodeRunState(t, codecs, state)
	var source SaveBatch
	require.NoError(t, codecs.Unmarshal(batches[1], &source))
	old := []byte(textID("Review the changing plan."))
	missing := strings.Repeat("a", len(old))
	task := &source.Checkpoint.Contexts[0].Task
	require.Equal(t, 1, bytes.Count(task.Data, old))
	task.Data = bytes.Replace(task.Data, old, []byte(missing), 1)
	digest, err := BatchDigest(&source, codecs)
	require.NoError(t, err)
	source.BatchId = digest
	wire, err := codecs.Marshal(&source)
	require.NoError(t, err)
	var batch SaveBatch
	require.NoError(t, codecs.Unmarshal(wire, &batch))
	result, err := state.Apply(&batch, codecs)
	require.NoError(t, err)
	const fields = "github.com/rickchristie/gent/SaveBatch.Checkpoint: " +
		"github.com/rickchristie/gent/Checkpoint.Contexts: " +
		"github.com/rickchristie/gent/ContextCheckpoint.Task: "
	assert.Equal(t, &ApplyStateResult{
		Status: ApplyInvalid, Reason: ApplyReasonInvalidData,
		Detail: fields + "gent: missing run text \"" + missing + "\" at this savepoint",
	}, result)
	assert.Equal(t, before, encodeRunState(t, codecs, state))
	stored, err := state.ApplyStoredBatch(wire, nil, codecs)
	require.NoError(t, err)
	assert.Equal(t, result, stored)
	assert.Equal(t, before, encodeRunState(t, codecs, state))
	applyRecordedState(t, state, codecs, batches[1])

	var document savedDocument
	require.NoError(t, json.Unmarshal(batches[0], &document))
	document.Data = bytes.Replace(document.Data, []byte("Review the changing plan."),
		[]byte("Change the original bytes."), 1)
	document.Digest = documentDigest(document.Data)
	changed, err := json.Marshal(document)
	require.NoError(t, err)
	assert.EqualError(t, codecs.Unmarshal(changed, &batch),
		"gent: run text digest mismatch for \""+string(old)+"\"")

	require.NoError(t, json.Unmarshal(batches[0], &document))
	var body map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(document.Data, &body))
	var defs map[string]string
	require.NoError(t, json.Unmarshal(body["texts"], &defs))
	defs[textID("unused")] = "unused"
	body["texts"], err = json.Marshal(defs)
	require.NoError(t, err)
	document.Data, err = json.Marshal(body)
	require.NoError(t, err)
	document.Digest = documentDigest(document.Data)
	changed, err = json.Marshal(document)
	require.NoError(t, err)
	assert.EqualError(t, codecs.Unmarshal(changed, &batch),
		"gent: run document contains an unused text definition")
}

func TestClonedTailKeepsItsReceiptAndText(t *testing.T) {
	type input struct{ maxEncodedBytes int }
	for _, in := range []input{{0}, {1 << 20}} {
		codecs := NewCodecRegistry(WithCodecLimits(CodecLimits{MaxEncodedBytes: in.maxEncodedBytes}))
		id, batches := recordedStateFixture(t, 2, codecs, nil)
		view := NewRunView(id)
		for _, wire := range batches {
			var batch SaveBatch
			require.NoError(t, codecs.Unmarshal(wire, &batch))
			plain := NewCodecRegistry(WithCodecCompression(CodecCompressionNone))
			bytes, err := plain.Marshal(&batch)
			require.NoError(t, err)
			size, err := codecs.uncompressedSize(&batch)
			require.NoError(t, err)
			assert.Equal(t, len(bytes), size)
			copy, err := cloneOwned(codecs, &batch)
			require.NoError(t, err)
			digest, err := BatchDigest(copy, codecs)
			require.NoError(t, err)
			assert.Equal(t, batch.BatchId, digest)
			applied, err := view.Apply(copy, codecs)
			require.NoError(t, err)
			require.Equal(t, ApplyApplied, applied.Status, applied.Detail)
		}
		parts := view.History.Entries[0].Messages[0].Parts
		assert.Equal(t, "Review the changing plan.", ContentText(parts))
	}
}

type cloneBatchRecord struct {
	Marker cloneJSONScalar
	Value  any
}

func TestNestedCloneKeepsBatchReceiptsAndOwnedEvents(t *testing.T) {
	type input struct {
		limit  int
		record bool
	}
	type expected struct{ marker cloneJSONScalar }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	source := NewCodecRegistry()
	run, documents := recordedStateFixture(t, 2, source, nil)
	var originals []*SaveBatch
	sourceState := NewRunState(run)
	for _, wire := range documents {
		var batch SaveBatch
		require.NoError(t, source.Unmarshal(wire, &batch))
		originals = append(originals, &batch)
		applyRecordedState(t, sourceState, source, wire)
	}
	require.Greater(t, len(originals), 1)
	wantState := encodeRunState(t, source, sourceState)
	for _, test := range []testCase{
		{"default", input{}, expected{}},
		{"bounded", input{limit: 1 << 20}, expected{}},
		{"scalar method", input{record: true}, expected{"mixed"}},
		{"bounded scalar method", input{limit: 1 << 20, record: true}, expected{"mixed"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			codecs := NewCodecRegistry(WithCodecLimits(CodecLimits{MaxEncodedBytes: test.input.limit}))
			byValue := make(map[int]SaveBatch)
			for i, batch := range originals {
				byValue[i] = *batch
			}
			var value any = originals
			input := [2]any{&value, byValue}
			var containing any = input
			if test.input.record {
				require.NoError(t, codecs.RegisterType("test.clone.record", 1, cloneBatchRecord{}))
				require.NoError(t, codecs.RegisterType("test.clone.marker", 1, cloneJSONScalar("")))
				containing = &cloneBatchRecord{Marker: "MIXED", Value: input}
			}
			copied, err := codecs.Clone(containing)
			require.NoError(t, err)
			if test.input.record {
				record := copied.(*cloneBatchRecord)
				assert.Equal(t, test.expected.marker, record.Marker)
				copied = record.Value
			}
			array := copied.([2]any)
			pointers := (*array[0].(*any)).([]*SaveBatch)
			values := array[1].(map[int]SaveBatch)
			var fromMap []*SaveBatch
			for i := range originals {
				batch := values[i]
				fromMap = append(fromMap, &batch)
			}
			for _, copies := range [][]*SaveBatch{pointers, fromMap} {
				state := NewRunState(run)
				for i, copy := range copies {
					digest, err := BatchDigest(copy, codecs)
					require.NoError(t, err)
					assert.Equal(t, originals[i].BatchId, digest)
					wire, err := codecs.Marshal(copy)
					require.NoError(t, err)
					assert.Equal(t, documents[i], wire)
					for _, status := range []ApplyStateStatus{ApplyApplied, ApplyDuplicate} {
						result, err := state.Apply(copy, codecs)
						require.NoError(t, err)
						require.Equal(t, &ApplyStateResult{Status: status}, result)
					}
				}
				assert.Equal(t, wantState, encodeRunState(t, codecs, state))
			}
			pointers[0].Events[0].EventName = "changed"
			damaged, err := NewRunState(run).Apply(pointers[0], codecs)
			require.NoError(t, err)
			assert.Equal(t, &ApplyStateResult{Status: ApplyInvalid, Reason: ApplyReasonInvalidData,
				Detail: "gent: batch digest mismatch"},
				damaged)
			for _, other := range []*SaveBatch{originals[0], fromMap[0]} {
				wire, err := codecs.Marshal(other)
				require.NoError(t, err)
				assert.Equal(t, documents[0], wire)
			}
		})
	}
}

// A private receipt basis belongs to its occurrence. It must not change the portable size
// limit, including when a batch is a map key and the encoder checks that key separately.
func TestBatchCloneUsesTheComponentByteLimit(t *testing.T) {
	source := NewCodecRegistry()
	_, documents := recordedStateFixture(t, 1, source, nil)
	var batch SaveBatch
	require.NoError(t, source.Unmarshal(documents[0], &batch))
	mapping := make(map[*SaveBatch]int)
	for i := range 12 {
		copy := batch
		mapping[&copy] = i
	}
	envelope, err := source.Encode(mapping)
	require.NoError(t, err)
	size := len(envelope.Data)
	type input struct{ limit int }
	type expected struct{ detail string }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, test := range []testCase{
		{"at limit", input{size}, expected{}},
		{"over limit", input{size - 1}, expected{fmt.Sprintf("gent: encoded value exceeds %d bytes",
			size-1)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := NewCodecRegistry(WithCodecLimits(CodecLimits{MaxEncodedBytes: test.input.limit}))
			value, err := r.Clone(mapping)
			if test.expected.detail != "" {
				assert.EqualError(t, err, test.expected.detail)
				assert.Nil(t, value)
				return
			}
			require.NoError(t, err)
			copies := value.(map[*SaveBatch]int)
			require.Len(t, copies, len(mapping))
			seen := make(map[int]bool)
			for copy, index := range copies {
				_, aliased := mapping[copy]
				assert.False(t, aliased)
				digest, err := BatchDigest(copy, r)
				require.NoError(t, err)
				assert.Equal(t, batch.BatchId, digest)
				seen[index] = true
			}
			for i := range 12 {
				assert.True(t, seen[i])
			}
		})
	}
}

func TestDetachedBatchCloneFitsItsStoredDocumentLimit(t *testing.T) {
	source := NewCodecRegistry()
	_, documents := recordedStateFixture(t, 1, source, nil)
	var tail SaveBatch
	wire := documents[len(documents)-1]
	require.NoError(t, source.Unmarshal(wire, &tail))
	require.True(t, tail.texts.missing)
	bounded := NewCodecRegistry(WithCodecLimits(CodecLimits{MaxEncodedBytes: len(wire)}))
	copy, err := cloneOwned(bounded, &tail)
	require.NoError(t, err)
	encoded, err := bounded.Marshal(copy)
	require.NoError(t, err)
	assert.Equal(t, wire, encoded)
}

func TestRunTextRecordsEachPhysicalRequest(t *testing.T) {
	codecs := NewCodecRegistry(WithCodecCompression(CodecCompressionNone))
	save := &runStateRecorder{codecs: codecs, capture: true}
	original := strings.Repeat("Submitted text ", 1000)
	effective := []string{
		strings.Repeat("First attempt ", 1000), strings.Repeat("Second attempt ", 1000),
	}
	calls := 0
	model := &requestOwnershipModel{}
	hooks := requestOwnershipHooks(func(r *ModelCallRequest) {
		r.Messages[0].Parts[0] = TextPart(effective[calls])
		calls++
	})
	config := &Config{Runtime: modelRuntime(model),
		Codecs: codecs, Recorder: save, Hooks: hooks}
	loop := &turnTestLoop{next: func(e *ExecutionContext) (*AgentLoopResult, error) {
		task, err := e.Task()
		if err != nil {
			return nil, err
		}
		for range effective {
			stream, err := e.GenerateModelStream(DefaultModelId, ModelCall{Id: "same-logical-call"},
				NewModelCallRequest(task.Messages))
			if err != nil {
				return nil, err
			}
			_, err = stream.Response()
			stream.Close()
			if err != nil {
				return nil, err
			}
		}
		return acceptTurnText(e, "Done.")
	}}
	runner := NewRunner[string](loop, config)
	handle, err := runner.NewExecutionContext(context.Background(), "physical requests")
	require.NoError(t, err)
	defer handle.Release()
	_, _, err = runner.NewTurn(handle, NewTask(TextPart(original)))
	require.NoError(t, err)
	view := NewRunView(handle.RunId())
	for i, data := range save.batches {
		var batch SaveBatch
		require.NoError(t, codecs.Unmarshal(data, &batch))
		got, err := view.Apply(&batch, codecs)
		require.NoError(t, err)
		require.Equal(t, ApplyApplied, got.Status)
		if i == len(save.batches)-1 {
			for _, body := range effective {
				assert.Equal(t, 1, bytes.Count(data, []byte(body)))
			}
		}
	}
	var began, finished []string
	for _, event := range view.Activity {
		switch call := event.Payload.(type) {
		case *BeforeModelCallEvent:
			began = append(began, ContentText(call.Request.Messages[0].Parts))
		case *AfterModelCallEvent:
			finished = append(finished, ContentText(call.Request.Messages[0].Parts))
		}
	}
	assert.Equal(t, effective, began)
	assert.Equal(t, effective, finished)
	assert.Equal(t, original, ContentText(view.History.Entries[0].Messages[0].Parts))
}
