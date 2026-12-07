Show an accepted run in Gent's reference explorer. First, use your registry to replay the saved
batches into a `*gent.RunView`. You can also load a saved view with the same registry.
[Replay a run](/storage/history/).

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
