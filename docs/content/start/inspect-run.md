For just the latest pause or completion, use `state.CurrentTurnOutcome()` after replaying the
RunStateSnapshot and its tail. [Read accepted outcomes](/storage/restore/#read-accepted-outcomes)
explains how to read the last finished turn while another is in progress.

For the full archive, use the known run ID and the same codec registrations used to save it.
If you already have a saved RunView, load it with `codecs.Unmarshal`.

## Replay stored batches

In `Recorder.Save`, store `batch.Receipt()` with the bytes from `codecs.Marshal(batch)` in one
transaction. The receipt contains the batch ID and its first and last event numbers. Read the
accepted head and its rows from the same database snapshot, with rows in ascending event order.

{{example:archive-replay}}

This archive scan expects each row exactly once. `ApplyStoredBatch` checks the row against the
document before it changes the view. A damaged document gives `ApplyInvalid`. A mismatch with
the row gives `ApplyInvalid` with `ApplyReasonReceiptMismatch`. A missing codec gives
`ApplyIncompatible` with `ApplyReasonCodecUnavailable`. Use `result.Reason` when the application
needs a different action for each cause. An error from application codec code is returned in `err`.

For a store that keeps only bytes, call `view.ApplyStoredBatch(data, nil, codecs)`. To recover
execution, use the same call on a RunState. [Restore and Continue](/storage/restore/).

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
  fetchAttachment: (ref, signal) => api.getRunAttachment(ref.runId, ref.id, signal),
});
```

The application callback returns a `Promise<Blob>` for one authorized file. The explorer calls it
only when the operator selects a preview. Omit the callback to show file metadata alone.
[Implement an AttachmentStore](/start/attachment-store/).
