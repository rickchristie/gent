package gent

import (
	"context"
	"errors"
	"fmt"
	"maps"
)

var (
	ErrIncompatibleCodec = errors.New("gent: incompatible storage format, schema or codec")
	ErrReceiptMismatch   = errors.New("gent: stored receipt mismatch")
	ErrArchiveIncomplete = errors.New("gent: replay cannot reach the requested event")
	ErrInvalidArchive    = errors.New("gent: invalid stored run data")
)

// StoredBatch carries the complete document and the index columns from the same commit.
type StoredBatch struct {
	Document []byte
	Receipt  BatchReceipt
}

// Batch decodes a fresh SaveBatch for a test and fails the test on a decode error.
// It reads only Document so a test can compare the saved receipt with a damaged index.
// Use ApplyStoredBatch for verified replay.
func (row StoredBatch) Batch(t interface {
	Helper()
	Fatalf(string, ...any)
}, codecs *CodecRegistry) *SaveBatch {
	t.Helper()
	var batch SaveBatch
	if err := codecs.Unmarshal(row.Document, &batch); err != nil {
		t.Fatalf("genttest: decode stored batch %q: %v", row.Receipt.BatchId, err)
		return nil
	}
	return &batch
}

// BatchReader reads the first limit matching rows in order of their unique first event.
// Both bounds apply to that first event and are inclusive. A short page ends the scan.
type BatchReader func(
	ctx context.Context, firstEventNumber, lastEventNumber, limit int,
) ([]StoredBatch, error)

// ReplayOptions sets a fixed inclusive head and a page size in batches. Zero selects 16.
type ReplayOptions struct {
	LastEventNumber int
	PageSize        int
}

// Replay extends the accepted archive through options.LastEventNumber. The reader must return
// complete rows for this run in ascending order of their first event. See BatchReader.
// On failure the view stays at its original cursor, even if earlier pages were valid.
// Use ApplyStoredBatch for individual deliveries, including retries.
func (view *RunView) Replay(
	ctx context.Context, codecs *CodecRegistry, read BatchReader, options ReplayOptions,
) error {
	state, result := view.checkedReplayState()
	if result != nil {
		return fmt.Errorf("%w: %s", ErrInvalidArchive, result.Detail)
	}
	// Keep only the new indexes private until the last page passes. The compact reducer reads
	// the accepted prefix without copying or appending to the caller's history and receipts.
	tail := &RunView{
		SchemaVersion: view.SchemaVersion, RunId: view.RunId, replay: state,
		LastAppliedEventSequenceNumber: view.LastAppliedEventSequenceNumber,
		History:                        HistorySnapshot{Revision: view.History.Revision},
	}
	replay := batchReplay{state: state, tail: tail}
	if err := replay.pages(ctx, codecs, read, options); err != nil {
		return err
	}
	if tail.LastAppliedEventSequenceNumber == view.LastAppliedEventSequenceNumber {
		return nil
	}
	if view.LastAppliedEventSequenceNumber != 0 {
		tail.Activity = append(view.Activity, tail.Activity...)
		tail.History.Entries = append(view.History.Entries, tail.History.Entries...)
		tail.History.Changes = append(view.History.Changes, tail.History.Changes...)
		maps.Copy(view.Batches, tail.Batches)
		tail.Batches = view.Batches
	}
	*view = *tail
	return nil
}

// Replay advances the recovery state through options.LastEventNumber or leaves it unchanged.
// Full replay and replay of the accepted tail after a RunStateSnapshot produce the same logical
// state. Use LoadRunState to check a stored snapshot and replay its tail in one call.
func (state *RunState) Replay(
	ctx context.Context, codecs *CodecRegistry, read BatchReader, options ReplayOptions,
) error {
	// Apply replaces the compact state and shares only immutable values with its predecessor.
	next := *state
	replay := batchReplay{state: &next}
	if err := replay.pages(ctx, codecs, read, options); err != nil {
		return err
	}
	*state = next
	return nil
}

type batchReplay struct {
	state *RunState
	tail  *RunView
}

func (replay *batchReplay) pages(
	ctx context.Context, codecs *CodecRegistry, read BatchReader, options ReplayOptions,
) error {
	runId := replay.state.RunId()
	cursor := replay.state.LastAppliedEventSequenceNumber()
	last, limit := options.LastEventNumber, options.PageSize
	if err := ctx.Err(); err != nil {
		return err
	}
	if runId == "" {
		return fmt.Errorf("%w: replay requires a run ID", ErrWrongRun)
	}
	if limit < 0 {
		return fmt.Errorf("gent: replay page size must be nonnegative, got %d", limit)
	}
	if limit == 0 {
		limit = 16
	}
	if cursor == last {
		return nil
	}
	if cursor > last {
		return incompleteArchive(runId, cursor, last)
	}
	if read == nil {
		return fmt.Errorf("gent: replay run %q needs a batch reader after event %d", runId, cursor)
	}
	if codecs == nil {
		return fmt.Errorf("%w: replay run %q needs a codec registry", ErrIncompatibleCodec, runId)
	}

	first := cursor + 1
	for {
		rows, err := read(ctx, first, last, limit)
		if err != nil {
			return fmt.Errorf("gent: read run %q batch starts %d..%d: %w", runId, first, last, err)
		}
		if len(rows) > limit {
			return fmt.Errorf("gent: reader for run %q returned %d rows, limit %d",
				runId, len(rows), limit)
		}
		if err := replay.page(ctx, codecs, rows, last); err != nil {
			return err
		}
		if len(rows) < limit {
			break
		}
		// Seek by the indexed start, not the accepted end. Even a full page that reaches
		// last can hide another row starting inside its final batch. Check before adding
		// one so a final event at the largest int cannot wrap the next query.
		start := rows[len(rows)-1].Receipt.FirstEventSequenceNumber
		if start == last {
			break
		}
		first = start + 1
	}
	if cursor := replay.state.LastAppliedEventSequenceNumber(); cursor != last {
		return incompleteArchive(runId, cursor, last)
	}
	return nil
}

func incompleteArchive(runId string, cursor, last int) error {
	return fmt.Errorf("%w: run %q reached event %d, expected %d",
		ErrArchiveIncomplete, runId, cursor, last)
}

func (replay *batchReplay) page(
	ctx context.Context, codecs *CodecRegistry, rows []StoredBatch, last int,
) error {
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		r := row.Receipt
		result, err := codecs.applyStoredBatch(row.Document, &r, replay.state, replay.apply)
		if err == nil && result.Status != ApplyApplied {
			err = replayFailure(result, replay.state.LastAppliedEventSequenceNumber())
		}
		if err != nil {
			return fmt.Errorf("gent: replay run %q batch %q events %d..%d: %w", replay.state.RunId(),
				r.BatchId, r.FirstEventSequenceNumber, r.LastEventSequenceNumber, err)
		}
		if cursor := replay.state.LastAppliedEventSequenceNumber(); cursor > last {
			return incompleteArchive(replay.state.RunId(), cursor, last)
		}
	}
	return ctx.Err()
}

func replayFailure(result *ApplyStateResult, cursor int) error {
	switch result.Status {
	case ApplyIncompatible:
		return fmt.Errorf("%w (%s): %s", ErrIncompatibleCodec, result.Reason, result.Detail)
	case ApplyDuplicate, ApplyReceiptRequired, ApplyCursorConflict:
		return fmt.Errorf("%w: batch cannot follow event %d (%s)", ErrEventGap, cursor, result.Status)
	}
	if result.Reason == ApplyReasonReceiptMismatch {
		return fmt.Errorf("%w: %s", ErrReceiptMismatch, result.Detail)
	}
	return fmt.Errorf("%w: %s", ErrInvalidArchive, result.Detail)
}

// Use the same decoder and reducers as ApplyStoredBatch. Check the run here while both IDs
// are available so callers can identify a wrong run without parsing a diagnostic string.
func (replay *batchReplay) apply(
	batch *SaveBatch, receipt *BatchReceipt, codecs *CodecRegistry,
) (*ApplyStateResult, error) {
	if batch.RunId != replay.state.RunId() {
		return nil, fmt.Errorf("%w: decoded batch belongs to %q", ErrWrongRun, batch.RunId)
	}
	if replay.tail == nil {
		return replay.state.apply(batch, receipt, codecs)
	}
	result, err := replay.tail.apply(batch, receipt, codecs)
	replay.state = replay.tail.replay
	return result, err
}
