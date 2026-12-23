package examples

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"

	"github.com/rickchristie/gent"
)

// docs:start attachment-table
type SQLiteFiles struct{ db *sql.DB }

func NewSQLiteFiles(ctx context.Context, db *sql.DB) (*SQLiteFiles, error) {
	_, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS gent_files (
		file_id TEXT NOT NULL PRIMARY KEY,
        body    BLOB NOT NULL
	)`)
	if err != nil {
		return nil, err
	}
	return &SQLiteFiles{db: db}, nil
}

// docs:end attachment-table

// docs:start attachment-put
func (files *SQLiteFiles) Put(ctx context.Context, ref *gent.AttachmentRef, src io.Reader) error {
	body, err := io.ReadAll(io.LimitReader(src, int64(ref.SizeBytes)+1))
	if err != nil {
		return err
	}
	if len(body) != ref.SizeBytes {
		return fmt.Errorf("attachment %q: got %d bytes, want %d", ref.Id, len(body), ref.SizeBytes)
	}

	// An exact retry skips the insert. Different bytes for the same key cause a primary key error.
	_, err = files.db.ExecContext(ctx, `
		INSERT INTO gent_files (file_id, body)
		SELECT ?1, ?2
		WHERE NOT EXISTS (
			SELECT 1 FROM gent_files WHERE file_id = ?1 AND body = ?2
		)`, ref.Id, body)
	return err
}

// docs:end attachment-put

// docs:start attachment-open
func (files *SQLiteFiles) Open(ctx context.Context, ref *gent.AttachmentRef) (
	io.ReadCloser, error,
) {
	const query = "SELECT body FROM gent_files WHERE file_id = ?"
	var body []byte
	if err := files.db.QueryRowContext(ctx, query, ref.Id).Scan(&body); err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(body)), nil
}

// docs:end attachment-open

// The handler supplies the replayed view for a run the viewer can access.
func (files *SQLiteFiles) preview(ctx context.Context, view *gent.RunView, id string,
	dst io.Writer) error {
	// docs:start attachment-check
	if !view.HasAttachment(id) {
		return fs.ErrNotExist
	}
	ref := &gent.AttachmentRef{Id: id}
	return copyAttachment(ctx, files, ref, dst)
	// docs:end attachment-check
}

func copyAttachment(ctx context.Context, files gent.AttachmentStore, ref *gent.AttachmentRef,
	dst io.Writer) error {
	// docs:start attachment-preview
	reader, err := files.Open(ctx, ref)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(dst, reader)
	return errors.Join(copyErr, reader.Close())
	// docs:end attachment-preview
}

// docs:start attachment-upload
func UploadReport(ctx context.Context, files gent.AttachmentStore, src io.ReadSeeker) (
	*gent.Task, error,
) {
	ref, err := gent.StoreAttachment(ctx, files, src, "application/pdf")
	if err != nil {
		return nil, err
	}
	return gent.NewTask(gent.TextPart("Summarize this report."), ref), nil
}

// docs:end attachment-upload

// docs:start attachment-queue
func QueueDocument(ctx context.Context, codecs *gent.CodecRegistry, files gent.AttachmentStore,
	task *gent.Task,
) ([]byte, error) {
	prepared, err := codecs.PrepareTask(ctx, task, files)
	if err != nil {
		return nil, err
	}
	return codecs.Marshal(prepared)
}

// docs:end attachment-queue
