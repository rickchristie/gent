package gent

import (
	"context"

	core "github.com/rickchristie/gent/internal/core"
)

// ValidateBundle reconstructs history from the complete activity sequence. A bundle cannot claim
// a cursor for missing events or silently substitute a newer selection for an older checkpoint.
func ValidateBundle(bundle RunView, registries ...*CodecRegistry) error {
	return core.ValidateBundle(bundle, registries...)
}

// StoredBatch pairs one complete CodecRegistry.Marshal document with the independent index
// columns saved from batch.Receipt(). Replay checks all three columns against the document.
type StoredBatch = core.StoredBatch

// BatchReader reads one run at a fixed accepted head. Return the first limit rows whose first
// event is in [firstEventNumber, lastEventNumber], in ascending order of that first event.
// Use a unique (run ID, first event) index. A short page means no more matches. Include
// overlapping rows. Never filter by a batch's last event.
// A page can start inside the last accepted batch so Gent can detect overlapping rows.
// Keep each page stable until the next call. Use the same consistent read for the head,
// optional RunStateSnapshot and rows. A reader error is available through errors.Is/As.
type BatchReader = core.BatchReader

// ReplayOptions selects an inclusive accepted event boundary and a page size in batches.
// Zero LastEventNumber means the empty prefix. Zero PageSize selects 16 batches.
type ReplayOptions = core.ReplayOptions

// StoredSnapshot pairs one CodecRegistry.MarshalRunState document with its indexed event
// sequence number. Save both from the same accepted Recorder.Save call.
type StoredSnapshot = core.StoredSnapshot

// LoadRunOptions selects a run and an inclusive accepted head. A nil Snapshot starts at event
// zero. PageSize has the same meaning as in ReplayOptions.
type LoadRunOptions = core.LoadRunOptions

// ErrIncompatibleCodec means a codec, format, run schema or checkpoint is unsupported.
var ErrIncompatibleCodec = core.ErrIncompatibleCodec

// ErrReceiptMismatch means the indexed batch ID or event positions differ from the document.
// It also applies to an incorrect RunStateSnapshot event number.
var ErrReceiptMismatch = core.ErrReceiptMismatch

// ErrArchiveIncomplete means replay ended short of the requested head or crossed it.
var ErrArchiveIncomplete = core.ErrArchiveIncomplete

// ErrInvalidArchive means a saved document or a replay transition failed validation.
var ErrInvalidArchive = core.ErrInvalidArchive

// LoadRunState checks the run ID and optional RunStateSnapshot, then replays complete batches
// to the requested head. Full replay and a snapshot plus its accepted tail recover the same
// logical state. No reader call is needed at the head. A supplied snapshot must be valid.
// An empty state has no execution to restore until the initial batch has been accepted.
//
// On failure the state is nil. As with RunState.Replay and RunView.Replay, use errors.Is with
// ErrWrongRun, ErrReceiptMismatch, ErrIncompatibleCodec, ErrInvalidArchive, ErrEventGap (a gap,
// overlap or duplicate), or ErrArchiveIncomplete. Reader and codec errors retain their causes.
func LoadRunState(
	ctx context.Context, codecs *CodecRegistry, read BatchReader, options LoadRunOptions,
) (*RunState, error) {
	return core.LoadRunState(ctx, codecs, read, options)
}
