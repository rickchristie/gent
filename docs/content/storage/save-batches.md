`Recorder.Save` is the persistence boundary. Store each complete batch before returning nil. A
queue, socket write, or partial batch does not satisfy this contract.

## Implement the recorder

Gent calls `Save` with one fixed batch. Use the Runner's registry and pass the batch and capture
callback to `PrepareSave`. Leave `Every` at zero for compaction only. Set it to 100
to also capture when a batch crosses a multiple of 100 events.
[Choose when to capture](/storage/run-state-snapshots/#choose-when-to-capture).

{{example:recorder-save}}

`PrepareSave` returns a `*gent.PreparedSave`. If encoding or capture fails, it returns nil and
an error. On success, the application's `ByteStore.Commit` stores these values together.

- Save `save.Batch.Document` and `save.Batch.Receipt`. The receipt gives the batch ID and both
  event positions for your index.
- If `save.Snapshot` is present, store its `Document` and `EventNumber` together. Otherwise,
  keep the previous RunStateSnapshot.
- If you want to read an answer without replay, store `save.Outcome` when present. It comes
  with a pause or completion, even when Gent skips the snapshot.
- To check file membership without replay, use `batch.Attachments()` on the original batch.
  [Index files during Save](/start/attachment-store/#index-files-during-save) and commit the
  links with the receipt.

Return each stored receipt and its document as a `gent.StoredBatch` for
[paged replay](/start/inspect-run/#replay-stored-batches). Use `ApplyStoredBatch` for one row.

Keep the complete document from Gent. A later batch can refer to earlier text and unchanged
[LoopData](/extend/loop-data/). To read the full values, apply that batch to the matching
RunState or RunView. Gent checks each reference before it advances the cursor.

Use Go `int` for these positions and for the snapshot interval. An empty run has cursor zero.
The first event has position one. A worker can use positions through `math.MaxInt`. Reading a
stored position above that limit returns a failure before the replay target changes.

The complete source includes a memory store for tests. It does not survive process exit. A durable
store must atomically accept bytes, the expected cursor, and the exact duplicate receipt. A shared
store must also verify the current writer lease or fence in that transaction.

Gent can reuse the typed values from the batch digest for the first encoding of that same
read-only batch during `Save`. Use the same registry as the Runner. A copy, a different registry,
or a later retry encodes the values again. Replay always verifies the receipt independently.

## Save an outcome for direct reads

In `Commit`, return early on an exact retry so an old batch cannot replace a newer result.
After the writer and receipt checks pass, set `run.Head` to the batch's last event number.
In the same transaction, keep the latest pause or completion with that position.

{{example:recorder-outcome}}

For a database, store `save.Outcome.Document` as supplied. You can put `Status`,
`TerminationReason` and `CompletedAt` in separate columns. The time comes from the original
pause or completion and stays the same on a retry. The document opens with
[`codecs.OpenOutcome`](/storage/restore/#open-a-saved-outcome) without reading attachments.

This standalone document includes the complete private root data at the same checkpoint.
Protect it like the run archive. Saving it costs one extra copy of that data on each
pause or completion. The checkpoint outcome inside a batch uses the existing component.
Serializing only `batch.Checkpoint.Outcome` omits the private data.

A nil `save.Outcome` means this batch has no new result. For example, starting a second turn
does not save the first answer again. Check the stored event number before you show an earlier
answer as current. Use [RunState](/storage/restore/#read-accepted-outcomes) to distinguish
the current turn from the last completed turn.

## Save usage with the batch

Inside `Recorder.Save`, read the absolute values at the end of this batch. A dashboard can
replace its stored totals in the transaction that advances the accepted position.

{{example:recorder-stats}}

`usage` holds the run totals. `replyUsage` covers the current turn, including work before a
pause. If your database layer handles JSON, declare `Stat gent.ModelUsagesByProvider` on the
run record and assign `run.Stat = usage`. Each call returns an independent map.

Leave the totals unchanged on an exact retry, even if a newer batch has already arrived.
Adding each batch's totals would count earlier work again. Store `replyTokens` separately if
the dashboard also needs the turn total. The counter map alone does not include turn baselines.

For example, a first turn with 1,100 tokens and a second turn with 770 tokens give 1,870 for
`runTokens` and 770 for `replyTokens`. After recovery, `state.Stats()` reads the same values
from a RunStateSnapshot and its accepted tail. A full archive exposes `view.Runtime.Stats()`.
See [usage by provider and model](/run/configuration/#usage-by-provider-and-model).

## Read usage from JSON

Your database layer can use Go's `encoding/json` without a Gent codec registry. Read the counts
by provider and then model. This example uses the `usage` map from the recorder.

{{example:usage-json}}

The local model used 51 input tokens, including 11 cache reads, and 7 output tokens. That leaves
40 uncached input tokens. Apply your prices to each count separately.

Before the first recorded model, the map encodes as `{}`. A missing provider or model returns
zero counts. Use `counts, ok := stored["local"]["policy"]` to check if the pair was recorded.

## Give the recorder to the Runner

Use your `store` implementation and a `codecs` registry from `gent.NewCodecRegistry()`. Register
custom saved types before use. Give the same registry to the recorder and the Runner:

{{example:recorder-runner}}

Create the execution context and call NewTurn as shown in [Hello World](/start/hello-world/).
The configured recorder receives saves from NewTurn and Continue, including the accepted task and
completed answer. Keep it on the Config used for [restoration](/storage/restore/) too.

The first batch defines the submitted prompt. Later batches can refer to text already present
at their accepted cursor. Each batch can be decoded and its receipt checked on its own. Apply it
to the matching RunState or RunView to read the earlier content. A RunStateSnapshot includes all
text needed to resume. New file contents stay in the attachment store throughout replay.
[Implement an AttachmentStore](/start/attachment-store/) shows how to keep them available.

## Accept a retry

`BatchId` identifies the exact batch contents. It is not an ordinal. An identical accepted retry
must return success without applying the batch again. Reject different content under the same
receipt. A failed acknowledgment can occur after commit; an error alone does not prove rejection.

## Savepoints and bounds

Gent saves admission, loop preparation and completion, managed tool boundaries, compaction, recovery
preparation, pauses, and completed outcomes. Model calls do not add independent saves. Unsaved model
work and its usage can repeat or disappear after interruption.

`RecordingConfig` sets pending event and byte bounds plus the save timeout. The defaults are 65,536
events, 64 MiB, and 30 seconds. Bounds are hard limits, not early-save triggers. The save context is
separate from model cancellation. Return storage errors; do not publish accepted output after a
failed or uncertain save.

See [RunStateSnapshots](/storage/run-state-snapshots/) for optional faster loading.

## Bound pending evidence

Set this on the same `config` before passing it to `executor.NewRunner`:

{{example:recording-bounds}}
