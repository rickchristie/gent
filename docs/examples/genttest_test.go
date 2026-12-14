package examples

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/genttest"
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
	for view.LastAppliedEventSequenceNumber < head {
		rows, err := tx.QueryContext(ctx, "SELECT batch_id, first, last, data FROM batches "+
			"WHERE run_id = ? AND first > ? ORDER BY first LIMIT 32", id,
			view.LastAppliedEventSequenceNumber)
		if err != nil {
			return nil, err
		}
		before := view.LastAppliedEventSequenceNumber
		err = readPage(view, rows, s.codecs)
		if err = errors.Join(err, rows.Close()); err != nil {
			return nil, err
		}
		if view.LastAppliedEventSequenceNumber == before || view.LastAppliedEventSequenceNumber > head {
			return nil, fmt.Errorf("archive does not reach the stored head %d", head)
		}
	}
	return s.codecs.MarshalRunViewDisplay(view)
}

func readPage(view *gent.RunView, rows *sql.Rows, codecs *gent.CodecRegistry) error {
	for rows.Next() {
		var receipt gent.BatchReceipt
		var data []byte
		if err := rows.Scan(&receipt.BatchId, &receipt.FirstEventSequenceNumber,
			&receipt.LastEventSequenceNumber, &data); err != nil {
			return err
		}
		result, err := view.ApplyStoredBatch(data, &receipt, codecs)
		if err != nil {
			return err
		}
		if result.Status != gent.ApplyApplied {
			return fmt.Errorf("replay %s: %s", result.Status, result.Detail)
		}
	}
	return rows.Err()
}

func (s viewService) insertRun(t *testing.T, run *genttest.RecordedRun) {
	t.Helper()
	ctx := t.Context()
	_, err := s.db.ExecContext(ctx, "CREATE TABLE runs (id TEXT PRIMARY KEY, task BLOB, head INTEGER)")
	require.NoError(t, err)
	_, err = s.db.ExecContext(ctx, "CREATE TABLE batches (run_id TEXT, batch_id TEXT, "+
		"first INTEGER, last INTEGER, data BLOB, PRIMARY KEY (run_id, first))")
	require.NoError(t, err)
	tx, err := s.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, "INSERT INTO runs VALUES (?, ?, ?)",
		run.RunId, run.SubmittedTaskJSON(t), run.Cursor())
	require.NoError(t, err)
	for _, row := range run.Rows() {
		r := row.Receipt
		_, err = tx.ExecContext(ctx, "INSERT INTO batches VALUES (?, ?, ?, ?, ?)",
			run.RunId, r.BatchId, r.FirstEventSequenceNumber, r.LastEventSequenceNumber, row.Document)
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
	service.insertRun(t, run)
	got, err := service.GetRunView(t.Context(), run.RunId)
	require.NoError(t, err)
	assert.Equal(t, run.RunViewDisplayJSON(t), got)
	// docs:end genttest-get-run-view

	rows := run.Rows()
	var batch gent.SaveBatch
	require.NoError(t, service.codecs.Unmarshal(rows[len(rows)-1].Document, &batch))
	// docs:start recorder-stats
	stats := batch.Runtime.Stats()
	runTokens := stats.GetCounter(gent.SCTotalTokens)
	replyTokens := stats.GetTurnCounter(gent.SCTotalTokens)
	counters, gauges := stats.Counters(), stats.Gauges()
	// docs:end recorder-stats
	assert.Equal(t, 58, runTokens)
	assert.Equal(t, 58, replyTokens)
	assert.Equal(t, run.RunView(t).Runtime.Stats().Counters(), counters)
	assert.Equal(t, run.RunState(t).Stats().Gauges(), gauges)
	assert.Equal(t, []ModelUsage{{"local", "policy", 51, 11, 7}}, modelUsage(stats))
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
	var snapshot []byte
	if batch.PreviousEventSequenceNumber == 0 {
		state, err := capture()
		if err != nil {
			return err
		}
		snapshot, err = r.codecs.MarshalRunState(state)
		if err != nil {
			return err
		}
	}
	return r.store.Commit(ctx, batch, data, snapshot)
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
	execCtx, err := worker.NewExecutionContext(ctx, "review")
	require.NoError(t, err)
	defer execCtx.Release()
	_, result, err := worker.NewTurn(execCtx, gent.NewTask(gent.TextPart("Check.")))
	require.ErrorIs(t, err, lost)
	require.Nil(t, result)
	var uncertain *gent.PersistenceError
	require.ErrorAs(t, err, &uncertain)
	// docs:end genttest-lose-ack

	// docs:start genttest-recover
	// The recorder already committed this exact batch. Its receipt makes the retry idempotent.
	require.NoError(t, recorder.Save(ctx, uncertain.Batch, nil))
	saved := store.Read(execCtx.RunId())
	require.Len(t, saved.Batches, 2)
	state, err := replayTail(saved.State, [][]byte{saved.Batches[1].Data}, codecs)
	require.NoError(t, err)

	replacement := genttest.NewHarness(t, steps).Runner(cfg)
	restored, err := replacement.Restore(ctx, state)
	require.NoError(t, err)
	require.Equal(t, gent.RestoreReady, restored.Status)
	defer restored.Context.Release()
	value, result, err := replacement.Continue(restored.Context)
	require.NoError(t, err)
	assert.Equal(t, gent.ExecutionFinished, result.Status)
	assert.Equal(t, "Approved.", value)
	// docs:end genttest-recover
}
