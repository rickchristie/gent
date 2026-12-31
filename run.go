package gent

import (
	core "github.com/rickchristie/gent/internal/core"
)

// RunSchemaVersion identifies the current logical schema for saved runs. Storage v6 uses
// schema 9. Future releases must read and replay that schema, including its batch receipts.
// The storage discriminator and versions of individual component codecs are independent.
const RunSchemaVersion = core.RunSchemaVersion

// RecordedEvent carries ordered execution evidence with a concrete, frozen payload.
// Consumers MUST NOT modify this envelope or any value reachable through its fields.
// Read fields only, including nested payload pointers, slices, maps, and byte buffers.
// Deduplicate Live previews by RunId, AttemptId, and EventSequenceNumber.
// Deduplicate Accepted events by RunId and EventSequenceNumber. A failed OnEvent can have sent
// data already; a delivery cursor is not a browser acknowledgment. Unsaved positions can be reused
// by another attempt. EventSequenceNumber defines order; Ts is for display and diagnostics.
type RecordedEvent = core.RecordedEvent

// RuntimeState preserves accepted accounting and identity allocation for the whole run.
// Read counters, turn usage and gauges with batch.Runtime.Stats() or view.Runtime.Stats().
// Approved saves accept it with the matching control checkpoint. Recovery restores these totals
// without recounting usage or allocating an identity that accepted work already used.
type RuntimeState = core.RuntimeState

// ContextRuntime is one context's accounting at a save boundary. Counters and gauges are absolute
// values, not changes to replay. The context's control state is stored in ContextCheckpoint.
type ContextRuntime = core.ContextRuntime

// SaveBatch is one persistence request for a consecutive group of events, accepted runtime, and
// at most one new control checkpoint. It can cover part of an iteration or several local steps.
//
// Sequence numbers belong to RecordedEvent.EventSequenceNumber. For example, a request with
// PreviousEventSequenceNumber = 1 and event numbers [2, 3, 4, 5] advances the saved position to 5.
// Its first event is PreviousEventSequenceNumber + 1; its last event supplies the new saved
// position.
// There is no separate save-request sequence number. BatchId identifies the request for retries.
//
// Use batch.Attachments() in Recorder.Save to index one reference per file ID in this batch.
// Store each run and file pair with the batch. Preserve earlier pairs across compaction.
// At every accepted cursor the combined IDs match RunView.HasAttachment. Both checks open
// no files. The application controls access to each run and file.
//
// SaveBatch must be stored atomically. Adapters enforce PreviousEventSequenceNumber and accept
// the same BatchId/digest only once. The application also checks its worker lease in that
// transaction.
// In Recorder.Save, CodecRegistry.PrepareSave returns the batch bytes, receipt, current outcome
// if present, and any RunStateSnapshot selected by SaveBatch.ShouldCaptureRunStateSnapshot.
// For a custom policy, use CodecRegistry.Marshal to preserve concrete content and metadata types.
// Store Receipt with the bytes for ApplyStoredBatch. Use MarshalRunState for the captured state.
// The Recorder sees complete checkpoint components. A stored batch can refer to the matching
// component in the last accepted checkpoint. Apply resolves these references before acceptance.
//
// A detached batch can verify its receipt without displaying all earlier text. Apply batches
// in order to resolve those references. Use a matching RunStateSnapshot for execution or a
// RunView at the same cursor for inspection. Each supplies its own text and checkpoint data.
// Files remain in the application store.
type SaveBatch = core.SaveBatch

// PreparedSave holds the bytes and index values for one storage transaction. Outcome is
// present only when this batch saves a pause or completion. A nil Snapshot keeps the previous
// RunStateSnapshot. Check the writer lease, cursor and duplicate receipts before committing.
type PreparedSave = core.PreparedSave

// StoredOutcome holds the current pause or completion and its index fields. Store Document
// as supplied and use [CodecRegistry.OpenOutcome] to read it without replaying the run.
// CompletedAt is the saved time of the pause or completion. The document contains the
// private root LoopData from the same checkpoint. Restrict access to trusted readers.
type StoredOutcome = core.StoredOutcome

// BatchReceipt identifies a complete batch and its inclusive event range in one run.
// Save batch.Receipt() with the bytes to verify indexed columns during ApplyStoredBatch.
type BatchReceipt = core.BatchReceipt

// Recorder is the application's persistence boundary. Configure it in Config when execution
// must survive worker replacement. Without a recorder, accepted state remains only in memory.
// Storage reads and worker ownership belong to the application; Gent owns capture and replay.
//
// Save must commit the complete batch before it returns success. A timeout can occur after
// commit. Reconcile the stored receipt before another worker writes. Retry the same content
// and BatchId so a lost acknowledgment cannot duplicate an action or advance usage twice.
// A capture describes the candidate state through this batch. Publish it with the batch or
// after the commit. Failure of later publication cannot undo an accepted batch.
//
// # Recovery invariant
//
// Gent guarantees the following invariant at each accepted savepoint:
//
//	full batch replay == RunStateSnapshot + accepted tail == accepted logical state
//
// Both replay paths must reach the same accepted event sequence position. Gent must retain all
// custom LoopData, required history, counters, accepted results, operation IDs, and framework
// continuation and recovery evidence. A RunStateSnapshot is optional replay acceleration; it must
// never be the only saved copy of custom data or the last completed turn's result. The application
// stores complete batches through Save; Gent owns coherent state capture, encoding, and replay.
// This invariant applies across Gent upgrades from storage v6 onward. Store each document once.
// Gent reads old framework data and preserves receipt identities without a storage migration.
//
// The invariant restores saved logical state, not a Go stack or identical future model output.
// Custom Next restarts at its entry point on restored data. Its author owns safe repeated local
// work and new operations. Managed recovery must reuse accepted results for the same operation and
// completed recovery preparation; it does not undo external effects or cover unmanaged calls.
type Recorder = core.Recorder

// RunView reconstructs the complete accepted archive from stored SaveBatch values. Apply advances
// its cursor and contents together without executing models, tools, Hooks, or output processing.
// It preserves original prompts, native and readable evidence, and compaction changes. It is an
// inspection view; use RunState for execution restoration. A compact RunStateSnapshot cannot
// replace earlier batches when the application needs the full archive.
//
// Inspect the saved request and result to explain an earlier decision. A policy lookup made
// today can return different text. Even the original task and active history alone cannot show
// changes made by a Hook. Live output lost before acceptance and reasoning that the provider
// never exposed are outside the archive.
//
// After checking access to the run, use view.HasAttachment(id) to check for an accepted file
// reference before opening the file or issuing a download link.
type RunView = core.RunView

// ErrEventGap means the expected saved cursor or consecutive event sequence does not match.
// An empty SaveBatch.Events also fails this requirement.
var ErrEventGap = core.ErrEventGap

// ErrWrongRun means a batch or event does not belong to the view's logical run.
var ErrWrongRun = core.ErrWrongRun

// ErrHistoryConflict means a history transition conflicts with accepted history state.
var ErrHistoryConflict = core.ErrHistoryConflict

// ErrPersistenceStopped means new acceptance was attempted while an earlier save was
// unresolved. Reconcile that exact request before resuming execution on a fresh context.
var ErrPersistenceStopped = core.ErrPersistenceStopped

// PersistenceError retains the exact uncertain batch. Do not issue new external work until the
// application reconciles this batch with storage or restores the last accepted run.
type PersistenceError = core.PersistenceError

// BatchDigest includes typed values, so distinct numeric or custom content types cannot share
// an identity merely because ordinary JSON would render them alike.
// It returns a SHA-256 hexadecimal digest of the request with BatchId cleared. Supply the run's
// codec registry for custom types; omitting it uses the default registry. Gent uses this digest
// as BatchId, and Apply recomputes it before accepting a new request or an exact duplicate.
func BatchDigest(batch *SaveBatch, registries ...*CodecRegistry) (string, error) {
	return core.BatchDigest(batch, registries...)
}
