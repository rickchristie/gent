package gent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/genttest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type prepareRecorder func(*gent.SaveBatch, func() (*gent.RunState, error)) error

func (save prepareRecorder) Save(_ context.Context, batch *gent.SaveBatch,
	capture func() (*gent.RunState, error),
) error {
	return save(batch, capture)
}

func TestPrepareSaveRoundTrip(t *testing.T) {
	type input struct {
		compression gent.CodecCompression
		interval    int
	}
	type expected struct {
		snapshot bool
		answer   string
		err      error
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []testCase{
		{"plain", input{gent.CodecCompressionNone, 1}, expected{true, "Ready.", nil}},
		{"compressed", input{gent.CodecCompressionSnappy, 1}, expected{true, "Ready.", nil}},
		{"compaction only", input{gent.CodecCompressionSnappy, 0}, expected{false, "Ready.", nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			codecs := gent.NewCodecRegistry(gent.WithCodecCompression(tc.in.compression))
			db := new(batchIndex)
			var first *gent.StoredSnapshot
			store := prepareRecorder(func(batch *gent.SaveBatch, capture func() (*gent.RunState, error),
			) error {
				calls := 0
				var state *gent.RunState
				save, err := codecs.PrepareSave(batch, func() (*gent.RunState, error) {
					calls++
					var err error
					state, err = capture()
					return state, err
				}, tc.in.interval)
				if err != nil {
					return err
				}
				// A separate encoding of the same input must produce the exact same documents.
				data, err := codecs.Marshal(batch)
				if err != nil {
					return err
				}
				row := gent.StoredBatch{Document: data, Receipt: batch.Receipt()}
				want := &gent.PreparedSave{Batch: row}
				if tc.want.snapshot {
					assert.Equal(t, 1, calls)
					snapshot, err := codecs.MarshalRunState(state)
					if err != nil {
						return err
					}
					want.Snapshot = &gent.StoredSnapshot{Document: snapshot,
						EventNumber: state.LastAppliedEventSequenceNumber()}
				} else {
					assert.Equal(t, 0, calls)
				}
				assert.Equal(t, want, save)
				if len(db.rows) == 0 {
					first = save.Snapshot
				}
				db.rows = append(db.rows, save.Batch)
				return nil
			})
			loop := contentLoop(func(execCtx *gent.ExecutionContext) (*gent.AgentLoopResult, error) {
				return acceptRootOutput(execCtx, "Ready.")
			})
			ctx := t.Context()
			runner, execCtx := newTestExecution(t, ctx, loop, &gent.Config{Codecs: codecs, Recorder: store})
			task := gent.NewTask(gent.TextPart(strings.Repeat("Shared prompt. ", 2000)))
			answer, _, err := runner.NewTurn(execCtx, task)
			require.ErrorIs(t, err, tc.want.err)
			assert.Equal(t, tc.want.answer, answer)
			require.Greater(t, len(db.rows), 1)
			head := db.rows[len(db.rows)-1].Receipt.LastEventSequenceNumber
			options := gent.LoadRunOptions{RunId: execCtx.RunId(), LastEventNumber: head, PageSize: 1}
			full, err := gent.LoadRunState(ctx, codecs, db.read, options)
			require.NoError(t, err)
			options.Snapshot = first
			tail, err := gent.LoadRunState(ctx, codecs, db.read, options)
			require.NoError(t, err)
			assert.Equal(t, full, tail)
			view := gent.NewRunView(execCtx.RunId())
			require.NoError(t, view.Replay(ctx, codecs, db.read, gent.ReplayOptions{LastEventNumber: head}))
			assert.Equal(t, full.CurrentTurnOutcome(), view.Checkpoint.Outcome)
		})
	}
}

func TestPrepareSaveFailures(t *testing.T) {
	// The short terminal batch reuses a large prompt. The standalone snapshot must include it.
	options := gent.WithCodecCompression(gent.CodecCompressionNone)
	codecs := gent.NewCodecRegistry(options)
	run := genttest.Record(t, genttest.Scenario{Codecs: codecs,
		Task: gent.NewTask(gent.TextPart(strings.Repeat("Large prompt. ", 3000)))})
	require.NoError(t, run.Err)
	rows := run.Rows()
	last := rows[len(rows)-1]
	var batch gent.SaveBatch
	require.NoError(t, codecs.Unmarshal(last.Document, &batch))
	state := run.RunState(t)
	other := batch
	other.BatchId = "another-attempt"
	prefix := run.Prefix(1)
	stale := prefix.RunState(t)
	failure := errors.New("capture failed")
	limit := func(size int) *gent.CodecRegistry {
		limits := gent.CodecLimits{MaxEncodedBytes: size}
		return gent.NewCodecRegistry(options, gent.WithCodecLimits(limits))
	}
	size := len(last.Document)
	small, medium := limit(size-1), limit(size)
	label := fmt.Sprintf("gent: prepare RunStateSnapshot for batch %q: ", batch.BatchId)
	invalid := &gent.SaveBatch{BatchId: "invalid", Events: []*gent.RecordedEvent{nil}}
	type input struct {
		registry *gent.CodecRegistry
		batch    *gent.SaveBatch
		state    *gent.RunState
		err      error
	}
	type expected struct {
		calls   int
		message string
		cause   error
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []testCase{
		{"empty", input{codecs, &gent.SaveBatch{}, nil, nil},
			expected{0, "gent: prepare save requires a nonempty batch", nil}},
		{"missing event", input{codecs, invalid, nil, nil},
			expected{0, `gent: prepare batch "invalid": nil event at position 0`, nil}},
		{"batch limit", input{small, &batch, state, nil},
			expected{0, fmt.Sprintf("gent: encode batch %q: gent: encoded value exceeds %d bytes",
				batch.BatchId, size-1), nil}},
		{"capture", input{codecs, &batch, nil, failure},
			expected{1, label + "capture: capture failed", failure}},
		{"missing state", input{codecs, &batch, nil, nil},
			expected{1, label + "capture returned no RunState", nil}},
		{"wrong run", input{codecs, &batch, gent.NewRunState("other"), nil},
			expected{1, label + fmt.Sprintf("%s: snapshot belongs to %q, batch to %q",
				gent.ErrWrongRun, "other", run.RunId), gent.ErrWrongRun}},
		{"wrong cursor", input{codecs, &batch, stale, nil},
			expected{1, label + fmt.Sprintf("%s: snapshot ends at batch %q event %d, "+
				"expected batch %q event %d", gent.ErrReceiptMismatch, rows[0].Receipt.BatchId,
				prefix.Cursor(), batch.BatchId, run.Cursor()), gent.ErrReceiptMismatch}},
		{"same cursor, different receipt", input{codecs, &other, state, nil},
			expected{1, fmt.Sprintf("gent: prepare RunStateSnapshot for batch %q: %s: "+
				"snapshot ends at batch %q event %d, expected batch %q event %d",
				other.BatchId, gent.ErrReceiptMismatch, batch.BatchId, run.Cursor(), other.BatchId,
				run.Cursor()), gent.ErrReceiptMismatch}},
		{"snapshot limit", input{medium, &batch, state, nil},
			expected{1, label + fmt.Sprintf("gent: encode RunStateSnapshot for run %q: "+
				"gent: encoded value exceeds %d bytes", run.RunId, size), nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			save, err := tc.in.registry.PrepareSave(tc.in.batch, func() (*gent.RunState, error) {
				calls++
				return tc.in.state, tc.in.err
			}, 1)
			assert.Nil(t, save)
			assert.Equal(t, tc.want.calls, calls)
			assert.EqualError(t, err, tc.want.message)
			if tc.want.cause != nil {
				assert.ErrorIs(t, err, tc.want.cause)
			}
		})
	}
	save, err := codecs.PrepareSave(&batch, nil, 1)
	assert.Nil(t, save)
	assert.EqualError(t, err, label+"missing capture callback")
}

type countedDetail string

type detailCodec struct{ calls atomic.Int64 }

func (*detailCodec) Type() string { return "test:detail" }
func (*detailCodec) Version() int { return 1 }
func (c *detailCodec) Encode(value any) (json.RawMessage, error) {
	c.calls.Add(1)
	return json.Marshal(value.(countedDetail))
}
func (*detailCodec) Decode(data json.RawMessage) (any, error) {
	var value countedDetail
	err := json.Unmarshal(data, &value)
	return value, err
}

func publishDetail(execCtx *gent.ExecutionContext) (*gent.AgentLoopResult, error) {
	execCtx.PublishCommonEvent("review", "Review", countedDetail("Approved."))
	return acceptRootOutput(execCtx, "Ready.")
}

func TestRecorderEncodingHasOneOwner(t *testing.T) {
	codecs, other := gent.NewCodecRegistry(), gent.NewCodecRegistry()
	codec := new(detailCodec)
	require.NoError(t, codecs.Register(countedDetail(""), codec))
	require.NoError(t, other.Register(countedDetail(""), codec))
	var recorded *gent.SaveBatch
	store := checkpointRecorder(func(ctx context.Context, batch *gent.SaveBatch) error {
		for _, event := range batch.Events {
			if _, ok := event.Payload.(*gent.CommonEvent); !ok {
				continue
			}
			recorded = batch
			before := codec.calls.Load()
			copy := *batch
			want, err := codecs.Marshal(&copy)
			if err != nil {
				return err
			}
			second, err := other.Marshal(batch)
			if err != nil {
				return err
			}
			assert.Equal(t, want, second)
			assert.Equal(t, before+2, codec.calls.Load())

			// A shared registry can give the receipt to only one writer, even on concurrent retries.
			const writers = 4
			type result struct {
				save *gent.PreparedSave
				err  error
			}
			results := make(chan result, writers)
			for range writers {
				go func() {
					save, err := codecs.PrepareSave(batch, nil, 0)
					results <- result{save, err}
				}()
			}
			for range writers {
				got := <-results
				if got.err != nil {
					return got.err
				}
				assert.Equal(t, &gent.PreparedSave{Batch: gent.StoredBatch{
					Document: want, Receipt: batch.Receipt()}}, got.save)
				got.save.Batch.Document[0] = 0
			}
			assert.Equal(t, before+2+writers-1, codec.calls.Load())
			digest, err := gent.BatchDigest(batch, codecs)
			if err != nil {
				return err
			}
			assert.Equal(t, batch.BatchId, digest)
			assert.Equal(t, before+2+writers, codec.calls.Load())
		}
		return ctx.Err()
	})
	runner, execCtx := newTestExecution(t, t.Context(), contentLoop(publishDetail),
		&gent.Config{Codecs: codecs, Recorder: store})
	_, _, err := runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Check.")))
	require.NoError(t, err)
	require.NotNil(t, recorded)
	before := codec.calls.Load()
	_, err = codecs.Marshal(recorded)
	require.NoError(t, err)
	assert.Equal(t, before+1, codec.calls.Load())
}

// A writer can lose its lease before it starts encoding. An exact retry after Save returns
// must use a fresh encoder even if the recorder still holds the original batch pointer.
func TestRecorderEncodingExpiresOnFailure(t *testing.T) {
	codecs := gent.NewCodecRegistry()
	codec := new(detailCodec)
	require.NoError(t, codecs.Register(countedDetail(""), codec))
	lease := errors.New("lost writer lease")
	var failed *gent.SaveBatch
	store := checkpointRecorder(func(ctx context.Context, batch *gent.SaveBatch) error {
		for _, event := range batch.Events {
			if _, ok := event.Payload.(*gent.CommonEvent); ok {
				failed = batch
				return lease
			}
		}
		return ctx.Err()
	})
	runner, execCtx := newTestExecution(t, t.Context(), contentLoop(publishDetail),
		&gent.Config{Codecs: codecs, Recorder: store})
	answer, result, err := runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Check.")))
	require.ErrorIs(t, err, lease)
	assert.Equal(t, "", answer)
	assert.Nil(t, result)
	require.NotNil(t, failed)
	before := codec.calls.Load()
	retry, err := codecs.PrepareSave(failed, nil, 0)
	require.NoError(t, err)
	assert.Equal(t, before+1, codec.calls.Load())
	document, err := codecs.Marshal(failed)
	require.NoError(t, err)
	assert.Equal(t, &gent.PreparedSave{Batch: gent.StoredBatch{Document: document,
		Receipt: failed.Receipt()}}, retry)
}
