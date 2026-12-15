package examples

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// This small backend reads the rows and head from one database transaction.
type viewService struct {
	db     *sql.DB
	codecs *gent.CodecRegistry
}

func (s viewService) GetRunView(ctx context.Context, id string) ([]byte, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var head int
	err = tx.QueryRowContext(ctx, "SELECT head FROM runs WHERE id = ?", id).Scan(&head)
	if err != nil || head == 0 {
		return nil, err
	}
	view := gent.NewRunView(id)
	options := gent.ReplayOptions{LastEventNumber: head, PageSize: 32}
	if err := view.Replay(ctx, s.codecs, batchReader(tx, id), options); err != nil {
		return nil, err
	}
	return s.codecs.MarshalRunViewDisplay(view)
}

// docs:start replay-sql
func batchReader(tx *sql.Tx, runId string) gent.BatchReader {
	return func(ctx context.Context, first, last, limit int) (page []gent.StoredBatch, err error) {
		rows, err := tx.QueryContext(ctx, `SELECT batch_id, first, last, data FROM batches
			WHERE run_id = ? AND first BETWEEN ? AND ?
			ORDER BY first LIMIT ?`, runId, first, last, limit)
		if err != nil {
			return nil, err
		}
		defer func() { err = errors.Join(err, rows.Close()) }()
		for rows.Next() {
			var row gent.StoredBatch
			r := &row.Receipt
			if err := rows.Scan(&r.BatchId, &r.FirstEventSequenceNumber,
				&r.LastEventSequenceNumber, &row.Document); err != nil {
				return nil, err
			}
			page = append(page, row)
		}
		return page, rows.Err()
	}
}

// docs:end replay-sql

func (s viewService) insertRows(
	t *testing.T, runId string, task []byte, head int, rows []gent.StoredBatch,
) {
	t.Helper()
	ctx := t.Context()
	_, err := s.db.ExecContext(ctx, "CREATE TABLE runs (id TEXT PRIMARY KEY, task BLOB, head INTEGER)")
	require.NoError(t, err)
	_, err = s.db.ExecContext(ctx, `CREATE TABLE batches (
		run_id TEXT, batch_id TEXT, first INTEGER, last INTEGER, data BLOB,
		PRIMARY KEY (run_id, first), UNIQUE (run_id, batch_id),
		CHECK (first >= 1 AND first <= last))`)
	require.NoError(t, err)
	tx, err := s.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, "INSERT INTO runs VALUES (?, ?, ?)", runId, task, head)
	require.NoError(t, err)
	for _, row := range rows {
		r := row.Receipt
		_, err = tx.ExecContext(ctx, "INSERT INTO batches VALUES (?, ?, ?, ?, ?)",
			runId, r.BatchId, r.FirstEventSequenceNumber, r.LastEventSequenceNumber, row.Document)
		require.NoError(t, err)
	}
	require.NoError(t, tx.Commit())
}

func TestGetRunViewWithGenttest(t *testing.T) {
	service := viewService{openAttachmentDB(t, filepath.Join(t.TempDir(), "runs.db")),
		gent.NewCodecRegistry()}
	// docs:start genttest-get-run-view
	run := genttest.Record(t, genttest.Scenario{
		Task: gent.NewTask(gent.TextPart("Check the report."), gent.PDFPart(genttest.SamplePDF())),
		Steps: genttest.Script{genttest.Answer{
			Text: "Approved.", Call: gent.ModelCall{Provider: "local", Model: "policy"},
			Usage: gent.GenerationInfo{InputTokens: 51, CachedInputTokens: 11, OutputTokens: 7,
				TotalTokens: 58},
		}},
		BatchCount: 37,
	})
	require.NoError(t, run.Err)
	rows := run.Rows()
	service.insertRows(t, run.RunId, run.SubmittedTaskJSON(t), run.Cursor(), rows)
	got, err := service.GetRunView(t.Context(), run.RunId)
	require.NoError(t, err)
	assert.Equal(t, run.RunViewDisplayJSON(t), got)
	// docs:end genttest-get-run-view

	// docs:start genttest-batch
	row := rows[len(rows)-1]
	batch := row.Batch(t, service.codecs)
	assert.Equal(t, row.Receipt, batch.Receipt())
	// docs:end genttest-batch
	// docs:start recorder-stats
	stats := batch.Runtime.Stats()
	usage := gent.ModelUsages(stats)
	runTokens := stats.GetCounter(gent.SCTotalTokens)
	replyTokens := stats.GetTurnCounter(gent.SCTotalTokens)
	counters, gauges := stats.Counters(), stats.Gauges()
	// docs:end recorder-stats
	assert.Equal(t, 58, runTokens)
	assert.Equal(t, 58, replyTokens)
	view := run.RunView(t)
	assert.Equal(t, view.Runtime.Stats().Counters(), counters)
	assert.Equal(t, run.RunState(t).Stats().Gauges(), gauges)
	want := gent.ModelUsage{Provider: "local", Model: "policy", InputTokens: 51,
		CachedInputTokens: 11, OutputTokens: 7}
	assert.Equal(t, []gent.ModelUsage{want}, usage)

	// docs:start model-usage
	saved := view.Runtime.Stats()
	conversation := gent.ModelUsages(saved)
	reply := gent.TurnModelUsages(saved)
	policy := gent.UsageFor(saved, "local", "policy")
	// docs:end model-usage
	assert.Equal(t, []gent.ModelUsage{want}, conversation)
	assert.Equal(t, []gent.ModelUsage{want}, reply)
	assert.Equal(t, want, policy)
}

func TestGetRunViewReceiptMismatch(t *testing.T) {
	type input struct{ fault genttest.ReplayFault }
	type expected struct{ err error }
	type testCase struct {
		in   input
		want expected
	}
	for _, tc := range []testCase{
		{input{genttest.ReceiptIDMismatch}, expected{gent.ErrReceiptMismatch}},
		{input{genttest.ReceiptStartMismatch}, expected{gent.ErrReceiptMismatch}},
		{input{genttest.ReceiptEndMismatch}, expected{gent.ErrReceiptMismatch}},
		{input{genttest.UnknownCodec}, expected{gent.ErrIncompatibleCodec}},
	} {
		t.Run(string(tc.in.fault), func(t *testing.T) {
			db := openAttachmentDB(t, filepath.Join(t.TempDir(), "runs.db"))
			fault := tc.in.fault
			// docs:start genttest-receipt
			c := genttest.ReplayCase(t, fault)
			service := viewService{db, c.Reader}
			rows := append(c.Prefix.Rows(), c.Row)
			service.insertRows(t, c.RunId, c.Prefix.AcceptedTaskJSON(t), c.AcceptedCursor, rows)

			got, err := service.GetRunView(t.Context(), c.RunId)
			assert.Nil(t, got)
			// docs:end genttest-receipt
			assert.ErrorIs(t, err, tc.want.err)
		})
	}
}

func TestTypedWorkerWithGenttest(t *testing.T) {
	// docs:start genttest-typed
	type decision struct {
		Approved bool `json:"approved"`
	}
	processor, err := output.NewJsonOutput[decision]()
	require.NoError(t, err)
	h := genttest.NewHarness(t, genttest.Script{
		genttest.Answer{Text: `{"approved":"yes"}`},
		genttest.Answer{Text: `{"approved":true}`},
	})
	worker := genttest.RunnerWithOutput(h, &gent.Config{}, processor)
	value, result, err := worker.Run(t.Context(), "review", gent.NewTask(gent.TextPart("Check.")))
	require.NoError(t, err)
	assert.Equal(t, gent.ExecutionFinished, result.Status)
	assert.Equal(t, decision{Approved: true}, value)
	// docs:end genttest-typed
}

// The application captures its first snapshot and keeps all later batches as the tail.
type firstSnapshotRecorder struct {
	codecs *gent.CodecRegistry
	store  *MemoryStore
}

func (r firstSnapshotRecorder) Save(ctx context.Context, batch *gent.SaveBatch,
	capture func() (*gent.RunState, error),
) error {
	data, err := r.codecs.Marshal(batch)
	if err != nil {
		return err
	}
	// This test needs exactly the first checkpoint, independent of the event interval.
	save := &gent.PreparedSave{Batch: gent.StoredBatch{Document: data, Receipt: batch.Receipt()}}
	if batch.PreviousEventSequenceNumber == 0 {
		state, err := capture()
		if err != nil {
			return err
		}
		snapshot, err := r.codecs.MarshalRunState(state)
		if err != nil {
			return err
		}
		save.Snapshot = &gent.StoredSnapshot{
			Document: snapshot, EventNumber: save.Batch.Receipt.LastEventSequenceNumber,
		}
	}
	return r.store.Commit(ctx, batch, save)
}

func TestRecoverWorkerWithGenttest(t *testing.T) {
	ctx := t.Context()
	codecs, store := gent.NewCodecRegistry(), NewMemoryStore()
	recorder := firstSnapshotRecorder{codecs, store}
	cfg := &gent.Config{Codecs: codecs, Recorder: recorder}
	// docs:start genttest-lose-ack
	steps := genttest.Script{genttest.Answer{Text: "Approved."}}
	h := genttest.NewHarness(t, steps)
	lost := errors.New("commit acknowledgement lost")
	h.At(genttest.AfterCommit(2)).FailOnce(lost)
	worker := h.Runner(cfg)
	task := gent.NewTask(gent.TextPart("Check."))
	_, result, err := worker.Run(ctx, "review", task)
	require.ErrorIs(t, err, lost)
	require.Nil(t, result)
	var uncertain *gent.PersistenceError
	require.ErrorAs(t, err, &uncertain)
	// docs:end genttest-lose-ack

	// docs:start genttest-recover
	// The recorder already committed this exact batch. Its receipt makes the retry idempotent.
	require.NoError(t, recorder.Save(ctx, uncertain.Batch, nil))
	runId := uncertain.Batch.RunId
	saved := store.Read(runId)
	require.Len(t, saved.Batches, 2)
	state, err := gent.LoadRunState(ctx, codecs, saved.read, gent.LoadRunOptions{
		RunId: runId, LastEventNumber: saved.Head, Snapshot: saved.Snapshot,
	})
	require.NoError(t, err)

	replacement := genttest.NewHarness(t, steps)
	value, result, err := replacement.Runner(cfg).Resume(ctx, state)
	require.NoError(t, err)
	assert.Equal(t, gent.ExecutionFinished, result.Status)
	assert.Equal(t, "Approved.", value)
	// docs:end genttest-recover
	assert.Equal(t, []genttest.Call{
		{Operation: genttest.NewTurnCall, RunId: runId, Task: task},
	}, h.Calls())
	assert.Equal(t, []genttest.Call{
		{Operation: genttest.RestoreCall, RunId: runId, Task: task, Cursor: saved.Head},
		{Operation: genttest.ContinueCall, RunId: runId},
	}, replacement.Calls())
}
