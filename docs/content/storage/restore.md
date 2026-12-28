Register the saved types before loading state. A ReAct reader can use
[`react.Codecs()`](/storage/codecs/#read-react-checkpoints) without creating a loop.
Bind current services when you create the Runner for recovery. Gent permits changed code and
configuration when saved data remains usable. Restore does not require an identical Runner version.
The current reader requires storage v6. Runs from Gent v0.26.0 and earlier need their old readers.
See [Storage compatibility](/storage/codecs/#upgrade-gent-with-saved-runs).

> Full batch replay and a RunStateSnapshot plus its accepted tail restore the same accepted logical
> state at the same position. Continue resumes that state. Future model output can differ.

## Replay all batches

Use the non-empty `runId` and read one fixed accepted head. Here `saved.Head` is the last
accepted event number. The [batch reader](/start/inspect-run/#read-a-page-from-sql) returns
complete documents with their stored receipts. Gent checks the rows and the final cursor.

{{example:restore-batches}}

You can also call `Replay` on a previously loaded state. It starts after the current cursor.
`PageSize` counts batches and defaults to 16. An empty run has head zero. An empty state has
no accepted work for a Runner to restore.

## Load a RunStateSnapshot

For a worker, use one call with or without a RunStateSnapshot. Read the head, snapshot and
batches from the same consistent storage read. Save the snapshot bytes in
`gent.StoredSnapshot.Document` and its accepted event number in `EventNumber`.

{{example:restore-state}}

With a nil `Snapshot`, Gent starts at event zero. With a snapshot, Gent checks its integrity,
run ID and indexed event number, then reads only the accepted tail. A snapshot at the head
needs no batch reads. An invalid snapshot returns an error and a nil state. Gent never silently
discards it to start a full replay.

## Replay errors

Use `errors.Is(err, gent.ErrIncompatibleCodec)` to check whether a reader lacks support for
saved data. The same errors apply to `LoadRunState`, `RunState.Replay` and `RunView.Replay`.

| Error | What to check |
| --- | --- |
| `ErrIncompatibleCodec` | Codec registration, storage format, run schema or checkpoint version |
| `ErrWrongRun` | The run ID on the target, batch or snapshot |
| `ErrReceiptMismatch` | Batch ID, first or last event, or the snapshot's indexed event number |
| `ErrEventGap` | Missing intermediate rows, overlaps, duplicates or wrong order |
| `ErrArchiveIncomplete` | Missing tail, head inside a batch, or cursor past the selected head |
| `ErrInvalidArchive` | Document, digest, data limits or invalid state transition |

A reader or application codec failure retains its cause. Cancellation stops replay. A failed
`Replay` leaves the whole target unchanged. Fix the cause and retry from that same target.
Use `ApplyStoredBatch` for an individual row when you need the exact `ApplyStateResult` or
expect duplicate delivery. For a byte-only store, pass nil for its optional receipt.

## Read accepted outcomes

If your recorder saved a [separate outcome document](#open-a-saved-outcome), you can skip replay
to read that result. After a replay, use RunState directly to compare two outcomes.

{{example:saved-turn-outcomes}}

| Latest accepted checkpoint | `current` | `completed` |
| --- | --- | --- |
| First turn in progress | nil | nil |
| First turn finished | First result | First result |
| Second turn in progress | nil | First result |
| Second turn paused | Second pause | First result |
| Second turn finished | Second result | Second result |

Both methods return a read-only `*gent.SavedOutcome`. Check for nil before reading `Result`.
A stop or a limit pauses the turn. A refusal or cancellation finishes it. A saved pause remains
visible until a later checkpoint is accepted. Use the worker's status to check if it has resumed.

For a successful text turn, decode the saved answer directly with the same codec registrations.

{{example:saved-text-answer}}

The type must match the stored value. An absent outcome or value returns an error. A saved nil
pointer can return nil without an error. For a worker that saved `json.RawMessage`, see
[Read a saved JSON answer](/agent/outputs/#read-a-saved-json-answer).

These reads open no attachments. If the value requires file bytes, `SavedOutputValue` returns
an error. Restore the context with an attachment store and call `runner.GetLastTurnResult(execCtx)`
to read the last completed turn with its bytes.

## Open a saved outcome

A service can return a read-only `*gent.Outcome` to other Go packages. Only the service needs
the codec registry. [Save the outcome](/storage/save-batches/#save-an-outcome-for-direct-reads)
with the batch. Keep the run ID and cursor with the document so you can select the correct turn.

After you check that `saved.Outcome` is present for the requested position, open it directly.

{{example:open-outcome}}

Check `err` before returning `opened`. Gent checks the document and the saved result. The caller
can inspect `opened.Result` and `opened.CompletedAt` before it decodes the answer. A refusal,
cancellation, stop or limit has no answer. Keep the refusal or limit details in `opened.Result`.

For `ExecutionFinished` with `TerminationSuccess`, read a text answer directly.

{{example:outcome-text}}

Check the error from each read. `Text` requires a saved string. For structured output, use
[`output.DecodeAnswer`](/agent/outputs/#read-a-saved-json-answer). A missing answer codec can
fail at this step. Each read decodes a fresh value and opens no attachments.

Use [`opened.RestoreLoopData(data)`](/extend/loop-data/#read-the-data-saved-with-an-answer)
to read the root data accepted with that completion or pause. Give it a fresh destination
with the saved checkpoint type and version. Earlier outcomes without data still open and
keep their answer. A request for the missing data returns an error.

Keep the original document for storage. The opened outcome holds the reader's registry in
memory. It cannot replace the batches or a RunStateSnapshot for recovery.

## Resume on a worker

If the caller reads the answer from storage, use `worker := runner.Recorded()`. Its `Run`
and `Resume` methods return only the execution result and error. Both require a recorder.
A missing recorder fails before admission or transfer of state. Typed and recorded calls
share the same validation, save and release rules. See [jobs with an optional
schema](/agent/outputs/#run-a-job-with-an-optional-schema).

For a new job, call `runner.Run(ctx, jobId, task)` once. Save the run ID from the first
accepted batch. The job name alone cannot identify an accepted run.

If storage shows an accepted task, load its state and call `runner.Resume(ctx, state)`.
Gent restores the saved task, calls `Continue` once and releases the context before returning.
No task argument is needed. Both worker methods return the typed value, result and error.
The [worker recovery example](/start/testing/#test-worker-recovery) covers a lost save
acknowledgement.

- A pause keeps the same turn open. Reload the latest accepted state before resuming.
- A completed turn gives `ExecutionNoActiveTurn` and zero output. To read the answer, use
  [the accepted outcome](/storage/restore/#read-accepted-outcomes) before transferring the state.
- If restore rejects the state, `Resume` returns zero output and a nil result. Use `errors.Is`
  with `gent.ErrInvalidArchive` or `gent.ErrIncompatibleCheckpoint`. The state remains yours.
- Once restore succeeds, the worker owns the state even if execution fails. Fix the cause
  and load the latest accepted state for the next attempt. Reconcile uncertain saves first.

## Prepare the context

Use `Restore` directly when you need the typed restore status or want to keep the handle for
later turns. Create the Runner with the current model, tools, recorder, subscribers, Hooks and
limits. See [Save batches](/storage/save-batches/#give-the-recorder-to-the-runner).

{{example:restore-context}}

A Ready Restore transfers state ownership. Other outcomes leave the input with the caller. Restore
creates local resources. It does not run models, recover tools, or process output.

For runs with file references, give the restored Runner access to the same attachment store.
Replay reads zero files. A later model call or a typed output can need the original bytes.
[Implement an AttachmentStore](/start/attachment-store/).

## Continue the task

{{example:restore-continue}}

After a completed turn, read GetLastTurnResult or call NewTurn with a new task. Continue does not
reset counters or grant a new allowance.

## Check expected outcomes

| Operation | Outcomes to handle |
| --- | --- |
| Decode RunState | Ready, Invalid, Incompatible |
| Batch replay | Applied, Duplicate, CursorConflict, ReceiptRequired, Invalid, Incompatible |
| Restore | Ready, Invalid, Incompatible |

Use Status for the replay decision. For Invalid or Incompatible, Reason identifies the cause.
Detail supplies diagnostic text. A failed application codec returns a nil result and a wrapped
error. [Replay reasons](/reference/events-and-results/#replay-and-load-states).
An empty ID is allowed at target construction but rejected at Apply or Restore. Gent never invents
an ID to make replay fit. Do not skip a gap or assume a missing duplicate receipt proves acceptance.
