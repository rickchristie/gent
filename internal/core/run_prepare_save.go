package gent

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// StoredOutcome pairs a standalone SavedOutcome document with its index fields.
// Open Document with [CodecRegistry.OpenOutcome] to read the result, any typed answer
// and the private root LoopData accepted at that same checkpoint.
type StoredOutcome struct {
	Document          json.RawMessage
	Status            ExecutionStatus
	TerminationReason TerminationReason
	CompletedAt       time.Time
}

// PreparedSave holds a complete batch and any RunStateSnapshot and outcome for the same commit.
type PreparedSave struct {
	Batch    StoredBatch
	Snapshot *StoredSnapshot
	Outcome  *StoredOutcome
}

// PrepareSave encodes the fixed batch from Recorder.Save and returns its receipt with the bytes.
// A pause or completion also supplies Outcome, independent of the snapshot interval. Other
// batches return a nil Outcome even when the checkpoint retains a previous turn's result.
//
// Call it during Save with Gent's capture callback. A nonpositive snapshotInterval selects
// compaction only. A positive interval also selects batches that cross an event multiple.
// After batch and outcome encoding succeed, PrepareSave calls capture once if
// SaveBatch.ShouldCaptureRunStateSnapshot selects this batch. Otherwise it skips capture.
//
// The caller owns the documents. On error there is no partial save. The application still
// checks the writer, cursor and duplicate receipt and commits all selected data atomically.
// A nil Snapshot leaves the previous RunStateSnapshot in place.
func (codecs *CodecRegistry) PrepareSave(
	batch *SaveBatch, capture func() (*RunState, error), snapshotInterval int,
) (*PreparedSave, error) {
	if batch == nil || len(batch.Events) == 0 {
		return nil, errors.New("gent: prepare save requires a nonempty batch")
	}
	for i, event := range batch.Events {
		if event == nil {
			return nil, fmt.Errorf("gent: prepare batch %q: nil event at position %d", batch.BatchId, i)
		}
	}
	data, err := codecs.Marshal(batch)
	if err != nil {
		return nil, fmt.Errorf("gent: encode batch %q: %w", batch.BatchId, err)
	}
	save := &PreparedSave{Batch: StoredBatch{Document: data, Receipt: batch.Receipt()}}
	if checkpoint := batch.Checkpoint; checkpoint != nil && checkpoint.Outcome != nil {
		saved, err := standaloneOutcome(checkpoint)
		if err != nil {
			return nil, fmt.Errorf("gent: prepare outcome for batch %q: %w", batch.BatchId, err)
		}
		save.Outcome, err = PrepareOutcome(codecs, saved)
		if err != nil {
			return nil, fmt.Errorf("gent: prepare outcome for batch %q: %w", batch.BatchId, err)
		}
	}
	if !batch.ShouldCaptureRunStateSnapshot(snapshotInterval) {
		return save, nil
	}
	save.Snapshot, err = codecs.prepareSnapshot(batch.RunId, save.Batch.Receipt, capture)
	if err != nil {
		return nil, fmt.Errorf("gent: prepare RunStateSnapshot for batch %q: %w", batch.BatchId, err)
	}
	return save, nil
}

// A standalone reader has no accepted prefix. Use the frozen component from this save,
// never another capture of mutable data. Leave the checkpoint and receipt untouched.
func standaloneOutcome(point *Checkpoint) (*SavedOutcome, error) {
	if len(point.Contexts) != 1 {
		return nil, errors.New("gent: standalone outcome requires one root checkpoint")
	}
	data := point.Contexts[0].Extensions["data"]
	if !validLoopData(&data) {
		return nil, errors.New("gent: standalone outcome requires complete root LoopData")
	}
	saved := *point.Outcome
	saved.LoopData = &data
	return &saved, nil
}

// CurrentStandaloneOutcome gives genttest the same component after resolving batch references.
func CurrentStandaloneOutcome(state *RunState) (*SavedOutcome, error) {
	if state.CurrentTurnOutcome() == nil {
		return nil, nil
	}
	return standaloneOutcome(state.data.Checkpoint)
}

// PrepareOutcome keeps the document and index fields identical for Recorder.Save and genttest.
func PrepareOutcome(codecs *CodecRegistry, saved *SavedOutcome) (*StoredOutcome, error) {
	if err := validateSavedOutcome(saved); err != nil {
		return nil, err
	}
	// A reader can open this document without the batch or its earlier text definitions.
	document, err := codecs.Marshal(saved)
	if err != nil {
		return nil, err
	}
	return &StoredOutcome{
		Document:          document,
		Status:            saved.Result.Status,
		TerminationReason: saved.Result.TerminationReason,
		CompletedAt:       saved.CompletedAt,
	}, nil
}

func (codecs *CodecRegistry) prepareSnapshot(
	runId string, receipt BatchReceipt, capture func() (*RunState, error),
) (*StoredSnapshot, error) {
	if capture == nil {
		return nil, errors.New("missing capture callback")
	}
	state, err := capture()
	if err != nil {
		return nil, fmt.Errorf("capture: %w", err)
	}
	if state == nil {
		return nil, errors.New("capture returned no RunState")
	}
	// A callback for a different attempt can have the right event number. Check the last
	// receipt as well, before giving the store a snapshot that could skip accepted work.
	if state.RunId() != runId {
		return nil, fmt.Errorf("%w: snapshot belongs to %q, batch to %q",
			ErrWrongRun, state.RunId(), runId)
	}
	last := receipt.LastEventSequenceNumber
	if state.LastAppliedEventSequenceNumber() != last || state.data.LastBatchId != receipt.BatchId {
		return nil, fmt.Errorf("%w: snapshot ends at batch %q event %d, expected batch %q event %d",
			ErrReceiptMismatch, state.data.LastBatchId, state.LastAppliedEventSequenceNumber(),
			receipt.BatchId, last)
	}
	snapshot, err := codecs.MarshalRunState(state)
	if err != nil {
		return nil, err
	}
	return &StoredSnapshot{Document: snapshot, EventNumber: last}, nil
}
