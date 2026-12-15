package gent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type pageQuery struct{ first, last, limit int }

// Match the SQL index on (run ID, first event). A row that crosses the head must reach Gent.
type batchIndex struct {
	rows    []gent.StoredBatch
	queries []pageQuery
}

func (db *batchIndex) read(
	ctx context.Context, first, last, limit int,
) ([]gent.StoredBatch, error) {
	db.queries = append(db.queries, pageQuery{first, last, limit})
	i := sort.Search(len(db.rows), func(i int) bool {
		return db.rows[i].Receipt.FirstEventSequenceNumber >= first
	})
	j := i
	for j < len(db.rows) && j-i < limit && db.rows[j].Receipt.FirstEventSequenceNumber <= last {
		j++
	}
	return db.rows[i:j], ctx.Err()
}

func TestReplayStoredPages(t *testing.T) {
	run := genttest.Record(t, genttest.Scenario{
		Task:       gent.NewTask(gent.TextPart("Read this."), gent.PDFPart(genttest.SamplePDF())),
		BatchCount: 37,
	})
	require.NoError(t, run.Err)
	rows := run.Rows()
	head := run.Cursor()
	after := func(n int) int { return rows[n-1].Receipt.FirstEventSequenceNumber + 1 }
	type input struct{ start, end, size int }
	type expected struct {
		queries []pageQuery
		err     error
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []testCase{
		{"full", input{0, 37, 0}, expected{[]pageQuery{
			{1, head, 16}, {after(16), head, 16}, {after(32), head, 16},
		}, nil}},
		{"tail", input{14, 37, 12}, expected{[]pageQuery{
			{run.Prefix(14).Cursor() + 1, head, 12}, {after(26), head, 12},
		}, nil}},
		{"older head", input{2, 12, 16}, expected{[]pageQuery{
			{run.Prefix(2).Cursor() + 1, run.Prefix(12).Cursor(), 16},
		}, nil}},
		{"at head", input{37, 37, 1}, expected{}},
		{"empty", input{}, expected{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, codecs := t.Context(), gent.NewCodecRegistry()
			start, end := run.Prefix(tc.in.start), run.Prefix(tc.in.end)
			options := gent.ReplayOptions{LastEventNumber: end.Cursor(), PageSize: tc.in.size}
			load := gent.LoadRunOptions{RunId: run.RunId, LastEventNumber: end.Cursor(),
				PageSize: tc.in.size}
			state := gent.NewRunState(run.RunId)
			if tc.in.start > 0 {
				state = start.RunState(t)
				load.Snapshot = &gent.StoredSnapshot{Document: start.RunStateSnapshotJSON(t),
					EventNumber: start.Cursor()}
			}
			wantState := end.RunState(t)
			if wantState == nil {
				wantState = gent.NewRunState(run.RunId)
			}
			db := &batchIndex{rows: rows}
			view := start.RunView(t)
			require.ErrorIs(t, view.Replay(ctx, codecs, db.read, options), tc.want.err)
			assert.Equal(t, tc.want.queries, db.queries)
			assert.Equal(t, end.RunView(t), view)
			display, err := codecs.MarshalRunViewDisplay(view)
			require.NoError(t, err)
			assert.Equal(t, end.RunViewDisplayJSON(t), display)

			db.queries = nil
			require.ErrorIs(t, state.Replay(ctx, codecs, db.read, options), tc.want.err)
			assert.Equal(t, tc.want.queries, db.queries)
			assert.Equal(t, wantState, state)

			db.queries = nil
			got, err := gent.LoadRunState(ctx, codecs, db.read, load)
			require.ErrorIs(t, err, tc.want.err)
			assert.Equal(t, tc.want.queries, db.queries)
			assert.Equal(t, wantState, got)
		})
	}
}

func TestReplayStoredFailures(t *testing.T) {
	type input struct{ fault genttest.ReplayFault }
	type expected struct{ cause error }
	type testCase struct {
		in   input
		want expected
	}
	for _, tc := range []testCase{
		{input{genttest.UnknownCodec}, expected{gent.ErrIncompatibleCodec}},
		{input{genttest.UnsupportedFormat}, expected{gent.ErrIncompatibleCodec}},
		{input{genttest.NewerRunSchema}, expected{gent.ErrIncompatibleCodec}},
		{input{genttest.UnsupportedCheckpoint}, expected{gent.ErrIncompatibleCodec}},
		{input{genttest.WrongRun}, expected{gent.ErrWrongRun}},
		{input{genttest.ReceiptIDMismatch}, expected{gent.ErrReceiptMismatch}},
		{input{genttest.ReceiptStartMismatch}, expected{gent.ErrReceiptMismatch}},
		{input{genttest.ReceiptEndMismatch}, expected{gent.ErrReceiptMismatch}},
		{input{genttest.Gap}, expected{gent.ErrEventGap}},
		{input{genttest.Overlap}, expected{gent.ErrEventGap}},
		{input{genttest.Duplicate}, expected{gent.ErrEventGap}},
		{input{genttest.OlderDuplicate}, expected{gent.ErrEventGap}},
		{input{genttest.DamagedJSON}, expected{gent.ErrInvalidArchive}},
		{input{genttest.DamagedDigest}, expected{gent.ErrInvalidArchive}},
		{input{genttest.CodecLimit}, expected{gent.ErrInvalidArchive}},
		{input{genttest.DecodeError}, expected{}},
		{input{genttest.ReceiptEncodeError}, expected{}},
	} {
		t.Run(string(tc.in.fault), func(t *testing.T) {
			c := genttest.ReplayCase(t, tc.in.fault)
			cause := tc.want.cause
			if cause == nil {
				cause = c.WantState.Err
				require.Error(t, cause)
			}
			read := func(context.Context, int, int, int) ([]gent.StoredBatch, error) {
				return []gent.StoredBatch{c.Row}, nil
			}
			// A duplicate already belongs to the prefix. Ask for one more event to make
			// Replay exercise the reader that returns this stale delivery.
			head := max(c.Prefix.Cursor()+1, c.AcceptedCursor)
			opts := gent.ReplayOptions{LastEventNumber: head}
			view := c.Prefix.RunView(t)
			assert.ErrorIs(t, view.Replay(t.Context(), c.Reader, read, opts), cause)
			assert.Equal(t, c.Prefix.RunView(t), view)
			initial := func() *gent.RunState {
				if c.Prefix.Cursor() == 0 {
					return gent.NewRunState(c.RunId)
				}
				return c.Prefix.RunState(t)
			}
			state := initial()
			assert.ErrorIs(t, state.Replay(t.Context(), c.Reader, read, opts), cause)
			assert.Equal(t, initial(), state)
		})
	}
}

func TestLoadRunStateChecksSnapshotBeforeReading(t *testing.T) {
	run := genttest.Record(t, genttest.Scenario{})
	require.NoError(t, run.Err)
	data := run.RunStateSnapshotJSON(t)
	head := run.Cursor()
	var future map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &future))
	future["formatVersion"] = json.RawMessage(`999`)
	unsupported, err := json.Marshal(future)
	require.NoError(t, err)
	type input struct {
		id           string
		cursor, head int
		document     []byte
	}
	type expected struct {
		state *gent.RunState
		cause error
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []testCase{
		{"exact", input{run.RunId, head, head, data}, expected{run.RunState(t), nil}},
		{"wrong ID", input{"other", head, head, data}, expected{nil, gent.ErrWrongRun}},
		{"wrong index", input{run.RunId, head - 1, head, data},
			expected{nil, gent.ErrReceiptMismatch}},
		{"past head", input{run.RunId, head, head - 1, data},
			expected{nil, gent.ErrArchiveIncomplete}},
		{"damaged", input{run.RunId, head, head, data[:20]}, expected{nil, gent.ErrInvalidArchive}},
		{"missing", input{run.RunId, 0, head, nil}, expected{nil, gent.ErrInvalidArchive}},
		{"future", input{run.RunId, head, head, unsupported},
			expected{nil, gent.ErrIncompatibleCodec}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := func(context.Context, int, int, int) ([]gent.StoredBatch, error) {
				t.Fatal("invalid or up-to-date snapshot must not read batches")
				return nil, nil
			}
			got, err := gent.LoadRunState(t.Context(), gent.NewCodecRegistry(), read,
				gent.LoadRunOptions{RunId: tc.in.id, LastEventNumber: tc.in.head,
					Snapshot: &gent.StoredSnapshot{Document: tc.in.document, EventNumber: tc.in.cursor}})
			assert.ErrorIs(t, err, tc.want.cause)
			assert.Equal(t, tc.want.state, got)
		})
	}
}

func TestLoadRunStateContinuesPausedTask(t *testing.T) {
	steps := genttest.Script{genttest.Stop{}, genttest.Answer{Text: "Approved."}}
	run := genttest.Record(t, genttest.Scenario{Steps: steps, BatchCount: 7})
	require.NoError(t, run.Err)
	require.Equal(t, gent.ExecutionPaused, run.Result.Status)
	type input struct{ snapshotAt int }
	type expected struct {
		value  string
		status gent.ExecutionStatus
		err    error
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	done := expected{"Approved.", gent.ExecutionFinished, nil}
	for _, tc := range []testCase{
		{"batches", input{0}, done},
		{"snapshot plus tail", input{2}, done},
		{"snapshot at head", input{7}, done},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, codecs := t.Context(), gent.NewCodecRegistry()
			options := gent.LoadRunOptions{RunId: run.RunId, LastEventNumber: run.Cursor(),
				PageSize: 2}
			if tc.in.snapshotAt > 0 {
				prefix := run.Prefix(tc.in.snapshotAt)
				options.Snapshot = &gent.StoredSnapshot{Document: prefix.RunStateSnapshotJSON(t),
					EventNumber: prefix.Cursor()}
			}
			db := &batchIndex{rows: run.Suffix(tc.in.snapshotAt).Rows()}
			state, err := gent.LoadRunState(ctx, codecs, db.read, options)
			require.NoError(t, err)
			data, err := codecs.MarshalRunState(state)
			require.NoError(t, err)
			assert.Equal(t, run.RunStateSnapshotJSON(t), data)
			h := genttest.NewHarness(t, steps[1:])
			loop := react.NewLoop(gent.DefaultModelId, output.NewTextOutput())
			worker := executor.NewRunner(loop, &gent.Config{Runtime: h.Runtime(), Codecs: codecs})
			restored, err := worker.Restore(ctx, state)
			require.NoError(t, err)
			require.Equal(t, gent.RestoreReady, restored.Status)
			defer restored.Context.Release()
			answer, result, err := worker.Continue(restored.Context)
			require.ErrorIs(t, err, tc.want.err)
			assert.Equal(t, tc.want.value, answer)
			assert.Equal(t, tc.want.status, result.Status)
		})
	}
}

func TestReplayPagesRejectLateFailure(t *testing.T) {
	run := genttest.Record(t, genttest.Scenario{BatchCount: 6})
	require.NoError(t, run.Err)
	rows, prefix := run.Rows(), run.Prefix(1)
	codecs := gent.NewCodecRegistry()
	unavailable := errors.New("storage offline")
	type input struct {
		last   int
		read   gent.BatchReader
		cancel bool
	}
	type expected struct{ cause error }
	type testCase struct {
		name string
		in   input
		want expected
	}
	index := func(rows []gent.StoredBatch) gent.BatchReader {
		return (&batchIndex{rows: rows}).read
	}
	readFailure := func(context.Context, int, int, int) ([]gent.StoredBatch, error) {
		return nil, unavailable
	}
	damaged := run.Rows()
	damaged[2].Receipt.BatchId = "wrong"
	for _, tc := range []testCase{
		{"missing tail", input{run.Cursor(), index(rows[:2]), false},
			expected{gent.ErrArchiveIncomplete}},
		{"missing middle", input{run.Cursor(), index(rows[3:]), false}, expected{gent.ErrEventGap}},
		{"storage", input{run.Cursor(), readFailure, false}, expected{unavailable}},
		{"receipt", input{run.Cursor(), index(damaged), false}, expected{gent.ErrReceiptMismatch}},
		{"cancel while reading", input{run.Cursor(), index(rows), true}, expected{context.Canceled}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := gent.ReplayOptions{LastEventNumber: tc.in.last, PageSize: 1}
			newRead := func() (context.Context, gent.BatchReader) {
				ctx, cancel := context.WithCancel(t.Context())
				t.Cleanup(cancel)
				return ctx, func(got context.Context, first, last, limit int) ([]gent.StoredBatch, error) {
					require.Same(t, ctx, got)
					if first == prefix.Cursor()+1 {
						return index(rows)(got, first, last, limit)
					}
					page, err := tc.in.read(got, first, last, limit)
					if tc.in.cancel {
						cancel()
					}
					return page, err
				}
			}
			ctx, read := newRead()
			view := prefix.RunView(t)
			assert.ErrorIs(t, view.Replay(ctx, codecs, read, opts), tc.want.cause)
			assert.Equal(t, prefix.RunView(t), view)
			state := prefix.RunState(t)
			ctx, read = newRead()
			assert.ErrorIs(t, state.Replay(ctx, codecs, read, opts), tc.want.cause)
			assert.Equal(t, prefix.RunState(t), state)
			ctx, read = newRead()
			got, err := gent.LoadRunState(ctx, codecs, read, gent.LoadRunOptions{
				RunId: run.RunId, LastEventNumber: tc.in.last, PageSize: 1,
				Snapshot: &gent.StoredSnapshot{
					Document: prefix.RunStateSnapshotJSON(t), EventNumber: prefix.Cursor(),
				},
			})
			assert.ErrorIs(t, err, tc.want.cause)
			assert.Nil(t, got)

			// The same targets can retry from the original cursor, with no duplicate entries.
			require.NoError(t, view.Replay(t.Context(), codecs, index(rows), opts))
			require.NoError(t, state.Replay(t.Context(), codecs, index(rows), opts))
			assert.Equal(t, run.RunView(t), view)
			assert.Equal(t, run.RunState(t), state)
		})
	}
}

func TestReplayAtOverlappingPageBoundary(t *testing.T) {
	run := genttest.Record(t, genttest.Scenario{})
	require.NoError(t, run.Err)
	codecs := gent.NewCodecRegistry()
	rows := run.Rows()
	// Insert a second verified row that starts inside a batch and ends exactly at the head.
	i := 0
	for i < len(rows) && rows[i].Receipt.FirstEventSequenceNumber ==
		rows[i].Receipt.LastEventSequenceNumber {
		i++
	}
	require.Less(t, i, len(rows))
	var batch gent.SaveBatch
	require.NoError(t, codecs.Unmarshal(rows[i].Document, &batch))
	batch.Events = batch.Events[1:]
	batch.PreviousEventSequenceNumber++
	id, err := gent.BatchDigest(&batch, codecs)
	require.NoError(t, err)
	batch.BatchId = id
	doc, err := codecs.Marshal(&batch)
	require.NoError(t, err)
	overlap := gent.StoredBatch{Document: doc, Receipt: batch.Receipt()}
	head := rows[i].Receipt.LastEventSequenceNumber
	prefix := run.Prefix(i)
	opts := gent.ReplayOptions{LastEventNumber: head, PageSize: 1}
	db := &batchIndex{rows: []gent.StoredBatch{rows[i], overlap}}
	view := prefix.RunView(t)
	err = view.Replay(t.Context(), codecs, db.read, opts)
	assert.ErrorIs(t, err, gent.ErrEventGap)
	assert.Equal(t, []pageQuery{
		{prefix.Cursor() + 1, head, 1}, {prefix.Cursor() + 2, head, 1},
	}, db.queries)
	assert.Equal(t, prefix.RunView(t), view)

	// A query for a head inside the first row must reject that row in full.
	opts.LastEventNumber--
	err = view.Replay(t.Context(), codecs, db.read, opts)
	assert.ErrorIs(t, err, gent.ErrArchiveIncomplete)
	assert.Equal(t, prefix.RunView(t), view)
}

func TestReplayRejectsInvalidRead(t *testing.T) {
	run := genttest.Record(t, genttest.Scenario{})
	require.NoError(t, run.Err)
	rows := run.Rows()
	type input struct {
		runId      string
		head, size int
	}
	type expected struct {
		err   string
		reads int
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []testCase{
		{"empty run ID", input{"", 0, 0},
			expected{"gent: wrong run identity: replay requires a run ID", 0}},
		{"negative page", input{run.RunId, 0, -1},
			expected{"gent: replay page size must be nonnegative, got -1", 0}},
		{"reader exceeds limit", input{run.RunId, run.Cursor(), 1},
			expected{fmt.Sprintf("gent: reader for run %q returned 2 rows, limit 1", run.RunId), 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			read := func(context.Context, int, int, int) ([]gent.StoredBatch, error) {
				reads++
				return rows[:2], nil
			}
			state, err := gent.LoadRunState(t.Context(), gent.NewCodecRegistry(), read,
				gent.LoadRunOptions{RunId: tc.in.runId, LastEventNumber: tc.in.head,
					PageSize: tc.in.size})
			assert.Nil(t, state)
			assert.EqualError(t, err, tc.want.err)
			assert.Equal(t, tc.want.reads, reads)
		})
	}
}
