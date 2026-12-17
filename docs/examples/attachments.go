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
		run_id  TEXT NOT NULL,
		file_id TEXT NOT NULL,
		body    BLOB NOT NULL,
		PRIMARY KEY (run_id, file_id)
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
		INSERT INTO gent_files (run_id, file_id, body)
		SELECT ?1, ?2, ?3
		WHERE NOT EXISTS (
			SELECT 1 FROM gent_files WHERE run_id = ?1 AND file_id = ?2 AND body = ?3
		)`, ref.RunId, ref.Id, body)
	return err
}

// docs:end attachment-put

// docs:start attachment-open
func (files *SQLiteFiles) Open(ctx context.Context, ref *gent.AttachmentRef) (
	io.ReadCloser, error,
) {
	const query = "SELECT body FROM gent_files WHERE run_id = ? AND file_id = ?"
	var body []byte
	if err := files.db.QueryRowContext(ctx, query, ref.RunId, ref.Id).Scan(&body); err != nil {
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
	ref := &gent.AttachmentRef{RunId: view.RunId, Id: id}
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
