package examples

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"io/fs"
	"path/filepath"
	"testing"
	"testing/iotest"

	"github.com/ncruces/go-sqlite3"
	// docs:start attachment-driver
	_ "github.com/ncruces/go-sqlite3/driver"
	_ "github.com/ncruces/go-sqlite3/embed"
	// docs:end attachment-driver
	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func openAttachmentDB(t *testing.T, filename string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", filename)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	return db
}

func TestSQLiteAttachmentRun(t *testing.T) {
	ctx := t.Context()
	filename := filepath.Join(t.TempDir(), "attachments.db")
	pdfBytes := []byte(`%PDF-1.4
Report
%%EOF`)
	var ref *gent.AttachmentRef
	if !t.Run("submit a PDF", func(t *testing.T) {
		files, err := NewSQLiteFiles(ctx, openAttachmentDB(t, filename))
		require.NoError(t, err)
		model := &scriptModel{Answer: "Report received."}
		runner := mediaRunner(model, files)
		execCtx, err := runner.NewExecutionContext(ctx, "report")
		require.NoError(t, err)
		defer execCtx.Release()

		// docs:start attachment-pdf
		task := gent.NewTask(gent.TextPart("Summarize this report."), gent.PDFPart(pdfBytes))
		answer, result, err := runner.NewTurn(execCtx, task)
		// docs:end attachment-pdf
		require.NoError(t, err)
		assert.Equal(t, "Report received.", answer)
		assert.Equal(t, &gent.ExecutionResult{Status: gent.ExecutionFinished,
			TurnId: execCtx.TurnId(), TerminationReason: gent.TerminationSuccess,
			Output: []gent.ContentPart{gent.TextPart("Report received.")}}, result)
		require.Len(t, model.Requests, 1)
		assert.Equal(t, task.Messages, model.Requests[0].Messages)

		saved, err := execCtx.Task()
		require.NoError(t, err)
		id := saved.Messages[0].Parts[1].(*gent.AttachmentRef).Id
		want := tt.FileRef(t, id, "application/pdf", pdfBytes)
		require.Equal(t, gent.NewTask(gent.TextPart("Summarize this report."), want), saved)
		ref = saved.Messages[0].Parts[1].(*gent.AttachmentRef)
	}) {
		return
	}

	// A new connection must serve the saved reference after the original store closes.
	files, err := NewSQLiteFiles(ctx, openAttachmentDB(t, filename))
	require.NoError(t, err)
	var preview bytes.Buffer
	require.NoError(t, copyAttachment(ctx, files, ref, &preview))
	assert.Equal(t, pdfBytes, preview.Bytes())
	reader, err := files.Open(ctx, &gent.AttachmentRef{Id: "missing"})
	assert.ErrorIs(t, err, sql.ErrNoRows)
	assert.Nil(t, reader)
}

func TestSQLiteAttachmentPreview(t *testing.T) {
	ctx := t.Context()
	files, err := NewSQLiteFiles(ctx, openAttachmentDB(t, filepath.Join(t.TempDir(), "files.db")))
	require.NoError(t, err)
	// docs:start genttest-attachments
	body := genttest.SamplePDF()
	run := genttest.Record(t, genttest.Scenario{Task: gent.NewTask(gent.PDFPart(body))})
	require.NoError(t, run.Err)
	refs := run.Prefix(1).Attachments(t)
	require.Len(t, refs, 1)
	ref := refs[0]
	// docs:end genttest-attachments
	require.NoError(t, files.Put(ctx, ref, bytes.NewReader(body)))

	type input struct{ view *gent.RunView }
	type expected struct {
		err  error
		body []byte
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, tc := range []testCase{
		{"before admission", input{run.Prefix(0).RunView(t)}, expected{err: fs.ErrNotExist}},
		{"accepted file", input{run.Prefix(1).RunView(t)}, expected{body: body}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var preview bytes.Buffer
			err := files.preview(ctx, tc.input.view, ref.Id, &preview)
			assert.Equal(t, tc.expected, expected{err, preview.Bytes()})
		})
	}
}

// This single-writer fixture can fail after both writes, before the transaction commits.
type indexedBatchStore struct {
	db        *sql.DB
	commitErr error
}

func (s indexedBatchStore) Commit(ctx context.Context, batch *gent.SaveBatch,
	save *gent.PreparedSave,
) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	receipt := save.Batch.Receipt
	_, err = tx.ExecContext(ctx, "INSERT INTO batches VALUES (?, ?, ?, ?, ?)", batch.RunId,
		receipt.BatchId, receipt.FirstEventSequenceNumber, receipt.LastEventSequenceNumber,
		save.Batch.Document)
	if err == nil {
		err = linkAttachments(ctx, tx, batch)
	}
	if err == nil {
		err = s.commitErr
	}
	if err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

func TestSQLiteAttachmentIndex(t *testing.T) {
	ctx := t.Context()
	db := openAttachmentDB(t, filepath.Join(t.TempDir(), "index.db"))
	files, err := NewSQLiteFiles(ctx, db)
	require.NoError(t, err)
	require.NoError(t, createAttachmentIndex(ctx, db))
	_, err = db.ExecContext(ctx, `CREATE TABLE batches (
		run_id TEXT, batch_id TEXT, first INTEGER, last INTEGER, data BLOB,
		PRIMARY KEY (run_id, first), UNIQUE (run_id, batch_id))`)
	require.NoError(t, err)
	upload := func() *gent.AttachmentRef {
		t.Helper()
		ref, err := gent.StoreAttachment(ctx, files, bytes.NewReader(genttest.SamplePDF()),
			"application/pdf")
		require.NoError(t, err)
		return ref
	}
	shared, separate := upload(), upload()
	require.Equal(t, shared.SHA256, separate.SHA256)
	require.NotEqual(t, shared.Id, separate.Id)
	failure := errors.New("lost writer lease")
	type input struct {
		task *gent.Task
		err  error
	}
	type expected struct {
		shared, separate bool
		batches, links   int
		err              error
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, tc := range []testCase{
		{"repeated file", input{gent.NewTask(shared, shared, separate), nil},
			expected{true, true, 3, 2, nil}},
		{"reuse across runs", input{gent.NewTask(shared, gent.TextPart(separate.Id)), nil},
			expected{true, false, 3, 1, nil}},
		{"rollback", input{gent.NewTask(shared), failure}, expected{err: failure}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			codecs := gent.NewCodecRegistry()
			store := indexedBatchStore{db: db, commitErr: tc.input.err}
			recorder := &BatchRecorder{Codecs: codecs, Store: store}
			h := genttest.NewHarness(t, genttest.Script{genttest.Answer{Text: "Done."}})
			loop := react.NewLoop(gent.DefaultModelId, output.NewTextOutput())
			runner := executor.NewRunner(loop, &gent.Config{Runtime: h.Runtime(),
				AttachmentStore: files, Codecs: codecs, Recorder: recorder})
			execCtx, err := runner.NewExecutionContext(ctx, t.Name())
			require.NoError(t, err)
			defer execCtx.Release()
			id := execCtx.RunId()
			_, _, err = runner.NewTurn(execCtx, tc.input.task)
			require.ErrorIs(t, err, tc.expected.err)
			check := func(ref *gent.AttachmentRef) bool {
				t.Helper()
				found, err := hasRunFile(ctx, db, id, ref.Id)
				require.NoError(t, err)
				return found
			}
			assert.Equal(t, tc.expected.shared, check(shared))
			assert.Equal(t, tc.expected.separate, check(separate))
			var batches, links int
			require.NoError(t, db.QueryRowContext(ctx, `SELECT
				(SELECT count(*) FROM batches WHERE run_id = ?1),
				(SELECT count(*) FROM gent_run_files WHERE run_id = ?1)`, id).Scan(&batches, &links))
			assert.Equal(t, tc.expected.batches, batches)
			assert.Equal(t, tc.expected.links, links)
		})
	}
}

func TestSQLiteAttachmentRetries(t *testing.T) {
	ctx := t.Context()
	db := openAttachmentDB(t, filepath.Join(t.TempDir(), "attachments.db"))
	files, err := NewSQLiteFiles(ctx, db)
	require.NoError(t, err)

	type input struct {
		body []byte
	}
	type expected struct {
		rows int
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, test := range []testCase{
		{"binary file", input{[]byte{0, 255, 128}}, expected{1}},
		{"empty file", input{[]byte{}}, expected{1}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ref, err := gent.StoreAttachment(ctx, files, bytes.NewReader(test.input.body),
				"application/octet-stream")
			require.NoError(t, err)
			const writers = 4
			writes := make(chan error, writers)
			for range writers {
				go func() { writes <- files.Put(ctx, ref, bytes.NewReader(test.input.body)) }()
			}
			for range writers {
				assert.NoError(t, <-writes)
			}
			var rows int
			require.NoError(t, db.QueryRowContext(ctx,
				"SELECT count(*) FROM gent_files WHERE file_id = ?", ref.Id).Scan(&rows))
			assert.Equal(t, test.expected.rows, rows)
			var preview bytes.Buffer
			require.NoError(t, copyAttachment(ctx, files, ref, &preview))
			assert.Equal(t, string(test.input.body), preview.String())
		})
	}
}

func TestSQLiteAttachmentFailedWrite(t *testing.T) {
	ctx := t.Context()
	files, err := NewSQLiteFiles(ctx, openAttachmentDB(t, filepath.Join(t.TempDir(), "files.db")))
	require.NoError(t, err)
	ref := &gent.AttachmentRef{Id: "file", SizeBytes: 3}
	body := []byte("PDF")
	require.NoError(t, files.Put(ctx, ref, bytes.NewReader(body)))

	type input struct{ reader io.Reader }
	type expected struct {
		cause   error
		message string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, test := range []testCase{
		{"different bytes", input{bytes.NewBufferString("new")},
			expected{cause: sqlite3.CONSTRAINT_PRIMARYKEY}},
		{"read error", input{iotest.ErrReader(io.ErrUnexpectedEOF)},
			expected{cause: io.ErrUnexpectedEOF}},
		{"short source", input{bytes.NewBufferString("ab")},
			expected{message: `attachment "file": got 2 bytes, want 3`}},
		{"long source", input{bytes.NewBufferString("abcd")},
			expected{message: `attachment "file": got 4 bytes, want 3`}},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := files.Put(ctx, ref, test.input.reader)
			if test.expected.cause != nil {
				assert.ErrorIs(t, err, test.expected.cause)
			} else {
				assert.EqualError(t, err, test.expected.message)
			}
			var preview bytes.Buffer
			require.NoError(t, copyAttachment(ctx, files, ref, &preview))
			assert.Equal(t, body, preview.Bytes())
		})
	}
}

// A queue and a worker use different connections. Neither needs the other's execution context.
func TestSQLiteAttachmentQueue(t *testing.T) {
	ctx, filename := t.Context(), filepath.Join(t.TempDir(), "queued.db")
	db := openAttachmentDB(t, filename)
	files, err := NewSQLiteFiles(ctx, db)
	require.NoError(t, err)
	body := genttest.SamplePDF()
	task, err := UploadReport(ctx, files, bytes.NewReader(body))
	require.NoError(t, err)
	task.Messages[0].Parts = append(task.Messages[0].Parts, gent.PDFPart(body))
	document, err := QueueDocument(ctx, gent.NewCodecRegistry(), files, task)
	require.NoError(t, err)
	worker, err := NewSQLiteFiles(ctx, openAttachmentDB(t, filename))
	require.NoError(t, err)
	var saved gent.Task
	require.NoError(t, gent.NewCodecRegistry().Unmarshal(document, &saved))
	first := saved.Messages[0].Parts[1].(*gent.AttachmentRef)
	second := saved.Messages[0].Parts[2].(*gent.AttachmentRef)
	assert.Equal(t, task.Messages[0].Parts[1], first)
	assert.NotEqual(t, first.Id, second.Id)
	assert.Equal(t, first.SHA256, second.SHA256)
	model := &scriptModel{Answer: "Report received."}
	answer, result, err := mediaRunner(model, worker).Run(ctx, "report", &saved)
	require.NoError(t, err)
	assert.Equal(t, "Report received.", answer)
	assert.Equal(t, gent.ExecutionFinished, result.Status)
	require.Len(t, model.Requests, 1)
	want := gent.NewTask(gent.TextPart("Summarize this report."),
		gent.PDFPart(body), gent.PDFPart(body))
	assert.Equal(t, want.Messages, model.Requests[0].Messages)
	var count int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM gent_files").Scan(&count))
	assert.Equal(t, 2, count)
}
