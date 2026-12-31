package gent

import (
	"context"
	"io"

	core "github.com/rickchristie/gent/internal/core"
)

// AttachmentRef identifies an immutable upload. Id is the storage key. SHA256 and SizeBytes
// verify the contents. The application authorizes each use of the file, including reuse in
// another conversation. Never trust a descriptor supplied directly by a client.
type AttachmentRef = core.AttachmentRef

// AttachmentStore saves immutable files by ID. Supply it in Config and to PrepareTask or
// StoreAttachment. The same store serves restored workers and authorized file previews.
// Put must make the complete file readable before returning success. Accept an exact retry
// and never overwrite different content. Each caller of Open must close the returned stream.
// A file can outlive an active message or belong to several runs. Retain it while any saved
// task, archive or recovery state still needs it.
//
// Gent stores inline files before it accepts their references. Task, history, Hooks,
// Subscribers and ExecutionResult.Output expose references in order. Inspection and replay
// read no files. Use Open for one file or ProviderContinuation.ReadItems for a specific
// native response. Model requests and typed outputs that require bytes load verified data.
type AttachmentStore = core.AttachmentStore

// StoreAttachment stores the entire file before a run exists and returns a new reference.
// Gent reads from offset zero twice. Keep src stable and close it after the call. Retain the
// returned reference to reuse the upload. A new call creates a new UUID even for equal bytes.
func StoreAttachment(ctx context.Context, store AttachmentStore, src io.ReadSeeker,
	mimeType string,
) (*AttachmentRef, error) {
	return core.StoreAttachment(ctx, store, src, mimeType)
}
