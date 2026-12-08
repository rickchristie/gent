package gent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Capture the complete portable target, including its private replay state. A cursor check
// alone would miss a rejected row that changed the history, checkpoint, or receipt index.
type storedBatchTarget struct {
	apply   func([]byte, *BatchReceipt, *CodecRegistry) (*ApplyStateResult, error)
	decoded func(*SaveBatch, *CodecRegistry) (*ApplyStateResult, error)
	capture func() []byte
}

func newStoredBatchTarget(
	t *testing.T, archive bool, runId string, codecs *CodecRegistry,
) storedBatchTarget {
	t.Helper()
	if archive {
		view := NewRunView(runId)
		return storedBatchTarget{view.ApplyStoredBatch, view.Apply, func() []byte {
			data, err := codecs.Marshal(view)
			require.NoError(t, err)
			return data
		}}
	}
	state := NewRunState(runId)
	return storedBatchTarget{state.ApplyStoredBatch, state.Apply, func() []byte {
		return encodeRunState(t, codecs, state)
	}}
}

func TestStoredBatchChecksRowsBeforeChangingReplayTarget(t *testing.T) {
	type input struct {
		data    []byte
		receipt *BatchReceipt
		prefix  int
	}
	type expected struct {
		state, view ApplyStateResult
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	codecs := NewCodecRegistry()
	runId, batches := recordedStateFixture(t, 2, codecs, nil)
	require.GreaterOrEqual(t, len(batches), 3)
	read := func(data []byte) *SaveBatch {
		var batch SaveBatch
		require.NoError(t, codecs.Unmarshal(data, &batch))
		return &batch
	}
	wire := func(value any) []byte {
		data, err := codecs.Marshal(value)
		require.NoError(t, err)
		return data
	}
	changed := func(edit func(*SaveBatch)) []byte {
		batch := read(batches[1])
		edit(batch)
		var err error
		batch.BatchId, err = BatchDigest(batch, codecs)
		require.NoError(t, err)
		return wire(batch)
	}
	first, next := read(batches[0]), read(batches[1])
	receipt := next.Receipt()
	require.Equal(t, BatchReceipt{BatchId: next.BatchId,
		FirstEventSequenceNumber: next.PreviousEventSequenceNumber + 1,
		LastEventSequenceNumber:  next.Checkpoint.EventSequenceNumber}, receipt)
	wrongId, wrongFirst, wrongLast := receipt, receipt, receipt
	wrongId.BatchId = ""
	wrongFirst.FirstEventSequenceNumber = 0
	wrongLast.LastEventSequenceNumber++
	mismatch := func(row BatchReceipt) ApplyStateResult {
		return ApplyStateResult{Status: ApplyInvalid, Reason: ApplyReasonReceiptMismatch,
			Detail: fmt.Sprintf("gent: stored receipt expects batch %q events %d..%d, "+
				"decoded batch %q events %d..%d", row.BatchId,
				row.FirstEventSequenceNumber, row.LastEventSequenceNumber, next.BatchId,
				next.PreviousEventSequenceNumber+1, next.Checkpoint.EventSequenceNumber)}
	}
	both := func(status ApplyStateStatus, reason ApplyFailureReason, detail string) expected {
		result := ApplyStateResult{Status: status, Reason: reason, Detail: detail}
		return expected{result, result}
	}
	badDigest := read(batches[1])
	badDigest.BatchId = "incorrect"
	var doc savedDocument
	require.NoError(t, json.Unmarshal(batches[1], &doc))
	doc.Digest = "incorrect"
	badDocument, err := json.Marshal(doc)
	require.NoError(t, err)
	wrongRun := read(batches[1])
	wrongRun.RunId = "other"
	firstReceipt := first.Receipt()
	gap := ApplyStateResult{Status: ApplyCursorConflict,
		Detail:                              "gent: batch does not follow the accepted event sequence",
		ExpectedPreviousEventSequenceNumber: firstReceipt.LastEventSequenceNumber,
		ReceivedPreviousEventSequenceNumber: receipt.LastEventSequenceNumber}
	needProof := ApplyStateResult{Status: ApplyReceiptRequired,
		Detail: "gent: prove this older batch's exact accepted receipt in storage"}
	duplicate := ApplyStateResult{Status: ApplyDuplicate}
	rows := []testCase{
		{"row ID", input{batches[1], &wrongId, 1}, expected{mismatch(wrongId), mismatch(wrongId)}},
		{"row start", input{batches[1], &wrongFirst, 1},
			expected{mismatch(wrongFirst), mismatch(wrongFirst)}},
		{"row end", input{batches[1], &wrongLast, 1},
			expected{mismatch(wrongLast), mismatch(wrongLast)}},
		{"mismatch on latest retry", input{batches[1], &wrongLast, 2},
			expected{mismatch(wrongLast), mismatch(wrongLast)}},
		{"mismatch on older retry", input{batches[1], &wrongLast, 3},
			expected{mismatch(wrongLast), mismatch(wrongLast)}},
		{"latest retry", input{batches[1], &receipt, 2}, expected{duplicate, duplicate}},
		{"old receipt", input{batches[0], &firstReceipt, 2}, expected{needProof, duplicate}},
		{"missing row", input{batches[2], nil, 1}, expected{gap, gap}},
		{"document digest", input{badDocument, nil, 1}, both(ApplyInvalid, ApplyReasonInvalidData,
			"gent: saved document digest mismatch")},
		{"batch digest", input{wire(badDigest), nil, 1}, both(ApplyInvalid, ApplyReasonInvalidData,
			"gent: batch digest mismatch")},
		{"wrong run", input{wire(wrongRun), nil, 1}, both(ApplyInvalid, ApplyReasonInvalidData,
			fmt.Sprintf("gent: expected run %q, received %q", runId, "other"))},
		{"wrong value", input{wire("hello"), nil, 1}, both(ApplyInvalid, ApplyReasonInvalidData,
			"gent: expected a SaveBatch document")},
		{"nil batch", input{wire((*SaveBatch)(nil)), nil, 1}, both(ApplyInvalid, ApplyReasonInvalidData,
			"gent: expected a non-nil SaveBatch document")},
		{"recovery snapshot", input{encodeRunState(t, codecs, NewRunState(runId)), nil, 1},
			both(ApplyInvalid, ApplyReasonInvalidData,
				"gent: expected a SaveBatch document, found \"github.com/rickchristie/gent/runStateData\"")},
		{"v3", input{[]byte(`{"formatVersion":3}`), nil, 1},
			both(ApplyIncompatible, ApplyReasonUnsupportedFormat,
				"gent: unsupported saved document version 3")},
		{"unsupported schema", input{changed(func(b *SaveBatch) { b.SchemaVersion++ }), nil, 1},
			both(ApplyIncompatible, ApplyReasonUnsupportedRunSchema, fmt.Sprintf(
				"gent: expected run schema %d; state has %d, batch has %d",
				RunSchemaVersion, RunSchemaVersion, RunSchemaVersion+1))},
		{"checkpoint version",
			input{changed(func(b *SaveBatch) { b.Checkpoint.SchemaVersion++ }), nil, 1},
			both(ApplyIncompatible, ApplyReasonUnsupportedCheckpoint, fmt.Sprintf(
				"gent: incompatible checkpoint: expected schema %d, received %d",
				RunSchemaVersion, RunSchemaVersion+1))},
		{"checkpoint phase",
			input{changed(func(b *SaveBatch) { b.Checkpoint.Phase = "unknown" }), nil, 1},
			both(ApplyIncompatible, ApplyReasonUnsupportedCheckpoint,
				`gent: unsupported recovery phase: "unknown"`)},
		{"checkpoint run", input{changed(func(b *SaveBatch) { b.Checkpoint.RunId = "other" }), nil, 1},
			both(ApplyInvalid, ApplyReasonInvalidData, fmt.Sprintf(
				"%s: expected checkpoint run %q, received %q", ErrWrongRun, runId, "other"))},
	}
	for _, test := range rows {
		for _, archive := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/archive=%t", test.name, archive), func(t *testing.T) {
				target := newStoredBatchTarget(t, archive, runId, codecs)
				for _, data := range batches[:test.in.prefix] {
					result, err := target.apply(data, nil, codecs)
					require.NoError(t, err)
					require.Equal(t, &ApplyStateResult{Status: ApplyApplied}, result)
				}
				before := target.capture()
				rowBytes := bytes.Clone(test.in.data)
				got, err := target.apply(test.in.data, test.in.receipt, codecs)
				require.NoError(t, err)
				want := test.want.state
				if archive {
					want = test.want.view
				}
				assert.Equal(t, &want, got)
				assert.Equal(t, rowBytes, test.in.data)
				assert.Equal(t, before, target.capture())
				if test.in.prefix < len(batches) {
					valid := read(batches[test.in.prefix])
					row := valid.Receipt()
					// A value root works as well as the Recorder's usual pointer root.
					result, err := target.apply(wire(*valid), &row, codecs)
					require.NoError(t, err)
					assert.Equal(t, &ApplyStateResult{Status: ApplyApplied}, result)
				}
			})
		}
	}
}

type storedBatchTestCodec struct {
	runStateCustomCodec
	version int
	calls   int
	encode  error
}

func (codec *storedBatchTestCodec) Encode(value any) (json.RawMessage, error) {
	if codec.encode != nil {
		return nil, codec.encode
	}
	return codec.runStateCustomCodec.Encode(value)
}

func (codec *storedBatchTestCodec) Version() int { return codec.version }

func (codec *storedBatchTestCodec) Decode(data json.RawMessage) (any, error) {
	codec.calls++
	return codec.runStateCustomCodec.Decode(data)
}

func TestStoredBatchCodecFailures(t *testing.T) {
	type input struct {
		version int
		failure error
		encode  error
	}
	type expected struct {
		result *ApplyStateResult
		calls  int
		err    string
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	writer := NewCodecRegistry()
	require.NoError(t, writer.Register(runStateCustomValue{}, runStateCustomCodec{}))
	runId, batches := recordedStateFixture(t, 1, writer, runStateCustomValue{Label: "example"})
	// Locate the first accepted event with the application's registered metadata.
	index := -1
	for i, data := range batches {
		var batch SaveBatch
		require.NoError(t, writer.Unmarshal(data, &batch))
		for _, event := range batch.Events {
			if change := recordedHistoryChange(event); change != nil {
				for _, entry := range change.AppendedEntries {
					if entry.Metadata["test:state"] != nil {
						index = i
					}
				}
			}
		}
		if index >= 0 {
			break
		}
	}
	require.Positive(t, index)
	const prefix = "github.com/rickchristie/gent/SaveBatch.Events: " +
		"github.com/rickchristie/gent/RecordedEvent.Payload: " +
		"github.com/rickchristie/gent/HistoryChange.AppendedEntries: " +
		"github.com/rickchristie/gent/HistoryEntry.Metadata: "
	fail := &fs.PathError{Op: "read", Path: "binding", Err: fs.ErrNotExist}
	missing := func(message string) expected {
		return expected{result: &ApplyStateResult{Status: ApplyIncompatible,
			Reason: ApplyReasonCodecUnavailable, Detail: prefix + message}}
	}
	tests := []testCase{
		{"unregistered", input{}, missing(`gent: unknown codec "test/run-state-value"`)},
		{"unsupported value version", input{version: 2},
			missing("gent: unsupported test/run-state-value version 1")},
		{"application decode error", input{version: 1, failure: fail},
			expected{calls: 1, err: "gent: decode SaveBatch: " +
				prefix + `gent: decode codec "test/run-state-value": ` + fail.Error()}},
		{"application encode error", input{version: 1, encode: fail},
			expected{calls: 1, err: fmt.Sprintf("gent: validate batch for run %q: ", runId) +
				"gent.SaveBatch.Events: gent.RecordedEvent.Payload: gent.HistoryChange.AppendedEntries: " +
				"gent.HistoryEntry.Metadata: encode test/run-state-value: " + fail.Error()}},
		{"valid detached batch", input{version: 1},
			expected{calls: 1, result: &ApplyStateResult{Status: ApplyApplied}}},
	}
	for _, test := range tests {
		for _, archive := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/archive=%t", test.name, archive), func(t *testing.T) {
				target := newStoredBatchTarget(t, archive, runId, writer)
				for _, data := range batches[:index] {
					result, err := target.apply(data, nil, writer)
					require.NoError(t, err)
					require.Equal(t, &ApplyStateResult{Status: ApplyApplied}, result)
				}
				before := target.capture()
				reader := NewCodecRegistry()
				binding := &storedBatchTestCodec{version: test.in.version, encode: test.in.encode,
					runStateCustomCodec: runStateCustomCodec{failure: test.in.failure}}
				if test.in.version != 0 {
					require.NoError(t, reader.Register(runStateCustomValue{}, binding))
				}
				result, err := target.apply(batches[index], nil, reader)
				assert.Equal(t, test.want.result, result)
				assert.Equal(t, test.want.calls, binding.calls)
				if test.want.err == "" {
					assert.NoError(t, err)
				} else {
					assert.EqualError(t, err, test.want.err)
					assert.ErrorIs(t, err, fs.ErrNotExist)
					var cause *fs.PathError
					assert.True(t, errors.As(err, &cause))
					assert.Same(t, fail, cause)
				}
				if result != nil && result.Status == ApplyApplied {
					// Compare every accepted value against ordinary typed replay.
					var batch SaveBatch
					reference := newStoredBatchTarget(t, archive, runId, writer)
					for _, data := range batches[:index+1] {
						require.NoError(t, writer.Unmarshal(data, &batch))
						applied, err := reference.decoded(&batch, writer)
						require.NoError(t, err)
						require.Equal(t, &ApplyStateResult{Status: ApplyApplied}, applied)
					}
					assert.Equal(t, reference.capture(), target.capture())
					return
				}
				assert.Equal(t, before, target.capture())
				result, err = target.apply(batches[index], nil, writer)
				require.NoError(t, err)
				assert.Equal(t, &ApplyStateResult{Status: ApplyApplied}, result)
			})
		}
	}
}

// A registry can bind the pointer type even though Gent owns the SaveBatch value type.
// Both wire roots occur through Recorder.Save and must retain their original receipts.
func TestStoredBatchRegisteredPointer(t *testing.T) {
	type input struct{ register bool }
	type expected struct{ result ApplyStateResult }
	type testCase struct {
		name string
		in   input
		want expected
	}
	applied := expected{ApplyStateResult{Status: ApplyApplied}}
	for _, test := range []testCase{
		{"built-in pointer", input{}, applied},
		{"registered pointer", input{true}, applied},
	} {
		t.Run(test.name, func(t *testing.T) {
			codecs := NewCodecRegistry()
			if test.in.register {
				require.NoError(t, codecs.RegisterType("test.batch-pointer", 1, (*SaveBatch)(nil)))
			}
			run, batches := recordedStateFixture(t, 2, codecs, nil)
			state, view := NewRunState(run), NewRunView(run)
			for _, wire := range batches {
				result, err := state.ApplyStoredBatch(wire, nil, codecs)
				require.NoError(t, err)
				require.Equal(t, &test.want.result, result)
				result, err = view.ApplyStoredBatch(wire, nil, codecs)
				require.NoError(t, err)
				require.Equal(t, &test.want.result, result)
			}
			assert.Equal(t, state, view.replay)
		})
	}
}
