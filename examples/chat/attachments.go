package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"

	"github.com/rickchristie/gent"
)

// Files and save receipts have separate lifetimes. Put can succeed before a batch is accepted.
// Keep this immutable object through an exact retry, and discard it when the demo is reset.
func (store *memoryStore) Put(_ context.Context, ref *gent.AttachmentRef, src io.Reader) error {
	body, err := io.ReadAll(src)
	if err != nil {
		return err
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	key := [2]string{ref.RunId, ref.Id}
	if old, ok := store.files[key]; ok {
		if !bytes.Equal(old, body) {
			return fmt.Errorf("storage: conflicting bytes for attachment %q", ref.Id)
		}
		return nil
	}
	if store.files == nil {
		store.files = make(map[[2]string][]byte)
	}
	store.files[key] = body
	return nil
}

func (store *memoryStore) Open(_ context.Context, ref *gent.AttachmentRef) (io.ReadCloser, error) {
	store.mu.Lock()
	body, exists := store.files[[2]string{ref.RunId, ref.Id}]
	store.mu.Unlock()
	if !exists {
		return nil, fs.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(body)), nil
}

func (app *application) handleAttachment(w http.ResponseWriter, r *http.Request) {
	runId := r.URL.Query().Get("runId")
	if !app.requireRun(w, runId) {
		return
	}
	// This local single-user example shares the run access check with the state endpoint.
	// A hosted application must check the authenticated user's access to this specific run.
	ref := &gent.AttachmentRef{RunId: runId, Id: r.URL.Query().Get("id")}
	src, err := app.store.Open(r.Context(), ref)
	if errors.Is(err, fs.ErrNotExist) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "Cannot open attachment.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment")
	w.Header().Set("Cache-Control", "private, no-store")
	_, writeErr := io.Copy(w, src)
	if err := errors.Join(writeErr, src.Close()); err != nil {
		log.Printf("serve attachment %q: %v", ref.Id, err)
	}
}
