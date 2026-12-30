To read a pause or completion without replay, call `codecs.PrepareSave` and
[store the outcome](/storage/save-batches/#save-an-outcome-for-direct-reads) with its batch.
A service can [open the document](/storage/restore/#open-a-saved-outcome) and return a
`*gent.Outcome`. Callers can read the answer without a codec registry.

If you store only the batches and optional RunStateSnapshot, use `state.CurrentTurnOutcome()`
after replay. [Read accepted outcomes](/storage/restore/#read-accepted-outcomes)
explains how to read the last finished turn while another is in progress. Use
`gent.SavedOutputValue[string](codecs, outcome)` for a saved text reply or
[decode a saved JSON answer](/agent/outputs/#read-a-saved-json-answer).

## Register ReAct checkpoints

An archive reader can load ReAct checkpoints without a model or output processor. Here
`catalog` supplies the [tool inputs](/agent/tools/#register-once-at-startup) for saved calls.

{{example:lookup-codecs}}

Omit `catalog` for runs without tools. For a reader without handlers, pass the saved tools'
[specifications](/storage/codecs/#keep-tool-inputs-readable-after-a-move) instead. Register
[application output types](/storage/codecs/#read-react-checkpoints) before decoding them.
If you already have a saved RunView, load it with `codecs.Unmarshal`.

## Replay stored batches

In [Recorder.Save](/storage/save-batches/#implement-the-recorder), call
`save, err := codecs.PrepareSave(batch, capture, 0)`. On success, store `save.Batch.Document`
and `save.Batch.Receipt` together with any `save.Snapshot` and outcomes you index. The receipt
contains the batch ID and its first and last event numbers.
Read the accepted head and the rows for one run from the same database snapshot.
Here `saved.Head` is the last accepted event number. `saved.read` is a `gent.BatchReader`.

{{example:archive-replay}}

Read `gent.ModelUsages(view.Runtime.Stats())` for the conversation or
`gent.TurnModelUsages(view.Runtime.Stats())` for the latest turn.
[Read usage by provider and model](/run/configuration/#usage-by-provider-and-model).
You can also [save a usage map as JSON](/storage/save-batches/#read-usage-from-json).

Gent checks each document, its receipt, and the final event number. A failure on any page
leaves the view unchanged. Call `Replay` again with a later head to extend a loaded view.
Use [replay errors](/storage/restore/#replay-errors) to distinguish an unavailable codec from
a gap or a damaged row.

## Read a page from SQL

Pass `batchReader(tx, runId)` in place of `saved.read`. Use the same transaction and consistent
read as the head query. Give the table a unique key on `(run_id, first)`.

{{example:replay-sql}}

Both inclusive bounds select the **first event** of a batch. Keep the first `limit` matches.
A short page ends the scan. If a page ends with events 10 through 15, Gent can ask for rows
starting at 11. A row starting at 13 would overlap. Filtering it out or starting at 16 would
hide that error. Return the original receipt columns even when they disagree with the document.

Use `view.ApplyStoredBatch(data, &receipt, codecs)` for one delivery that can be a retry. It
returns a typed status and reason. A store with only the bytes can pass nil for the receipt.
For [worker recovery](/storage/restore/), use the same page reader with `gent.LoadRunState`.

## Send the display JSON

After you check the operator's access to the run, write the document to your HTTP response.

{{example:archive-display}}

The document contains the original prompts, effective requests, and tool diagnostics. Repeated
content shares a local reference. Your server can apply HTTP gzip to reduce transfer bytes.

## Open the explorer

Copy Gent's `examples/chat/web/explorer` directory into your application. Load its stylesheet.
Pass the exact response text to the component.

```js
import {createRunExplorer} from '/explorer/index.js';

const response = await fetch('/api/runs/' + runId + '/display');
if (!response.ok) throw new Error('Cannot open this run.');

createRunExplorer(host, {kind: 'view', json: await response.text()}, {
  fetchAttachment: (ref, signal) => api.getRunAttachment(runId, ref.id, signal),
});
```

The application callback returns a `Promise<Blob>` for one authorized file. The explorer calls it
only when the operator selects a preview. On the server, check run and file access. Verify
membership with `view.HasAttachment(id)` or a
[saved file index](/start/attachment-store/#index-files-during-save). Omit the callback to show
file metadata alone. Serve the explorer on HTTPS or localhost for digest checks.
[Implement an AttachmentStore](/start/attachment-store/).
