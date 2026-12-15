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

Return each stored receipt and its document as a `gent.StoredBatch` for
[paged replay](/start/inspect-run/#replay-stored-batches). Use `ApplyStoredBatch` for one row.

Use Go `int` for these positions and for the snapshot interval. An empty run has cursor zero.
The first event has position one. A worker can use positions through `math.MaxInt`. Reading a
stored position above that limit returns a failure before the replay target changes.

The complete source includes a memory store for tests. It does not survive process exit. A durable
store must atomically accept bytes, the expected cursor, and the exact duplicate receipt. A shared
store must also verify the current writer lease or fence in that transaction.

Gent can reuse the typed values from the batch digest for the first encoding of that same
read-only batch during `Save`. Use the same registry as the Runner. A copy, a different registry,
or a later retry encodes the values again. Replay always verifies the receipt independently.

## Save usage with the batch

Inside `Recorder.Save`, read the absolute values at the end of this batch. A dashboard can
replace its stored totals in the transaction that advances the accepted position.

{{example:recorder-stats}}

`usage` contains the run totals by provider and model. Each row has `Provider`, `Model`,
`InputTokens`, `CachedInputTokens` and `OutputTokens`. Cached tokens are part of input.
Use `gent.TurnModelUsages(stats)` for the current reply.

Leave the totals unchanged on an exact retry, even if a newer batch has already arrived.
Adding each batch's totals would count earlier work again. The maps contain run counters and
current gauges. Store `replyTokens` separately if the dashboard also needs the turn total.
The counter map alone does not include turn baselines.

For example, a first turn with 1,100 tokens and a second turn with 770 tokens give 1,870 for
`runTokens` and 770 for `replyTokens`. After recovery, `state.Stats()` reads the same values
from a RunStateSnapshot and its accepted tail. A full archive exposes `view.Runtime.Stats()`.
See [usage by provider and model](/run/configuration/#usage-by-provider-and-model).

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
