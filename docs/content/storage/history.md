RunState keeps the compact logical state needed for execution. RunView reconstructs the complete
accepted archive. Compaction changes active selection, not archived originals.

## Reconstruct the archive

Start with `gent.NewRunView(runId)` and call `view.Replay(ctx, codecs, read, options)`. Gent
checks every row and the final cursor against the accepted head. Use
`view.ApplyStoredBatch(row.Document, &row.Receipt, codecs)` for a single delivery.
[Quick Start replay example](/start/inspect-run/#replay-stored-batches).

Read RunView's events, history, requests, responses, tool evidence, and accepted outcomes as
read-only values. EventSequenceNumber defines event order. Timestamps are for display and diagnosis.

Use `CodecRegistry.Marshal` and `Unmarshal` to store and load a reconstructed RunView. The loaded
view can accept later batches. Loading checks that its retained execution projection agrees with
the archive. This check compares saved logical values, including pointer-keyed metadata. Decoded
copies have separate mutable values; they do not need the same process addresses.

## Display an archive

Call `codecs.MarshalRunViewDisplay(view)` on the registry that replayed the archive. Display
version 1 uses the public RunView paths and shares repeated values inside one JSON document.
The explorer shows custom values through their registered codec when needed. If that codec
cannot encode a field, its type, path, and error stay visible beside the other fields.
Maps with application key types show ordered key and value pairs. The key keeps its codec data,
even when two keys cannot be distinguished by a JSON property name. A registered record shows
both nil and empty collections, so an operator can distinguish inherited and cleared settings.
A pointer uses the codec bound to the pointer, or the representation of its target.
[Inspect a saved run](/start/inspect-run/).

## Compare original and effective content

The archive retains original tasks, effective Hook inputs, native response evidence, rejected
candidates, corrections, processed output, and compaction changes. Source identities connect
accepted answers to their candidates. A trace is a display view of this evidence.

A compact RunStateSnapshot plus its tail cannot reconstruct earlier archive history that the
application no longer retains. Unsaved live output and provider reasoning that was not exposed are
outside the archive guarantee. Loading the archive must not run models, tools, or output validation.

See [Save batches](/storage/save-batches/) for accepted savepoints and
[Restore and Continue](/storage/restore/) for recovery. For related contracts, see
[Compaction](/run/compaction/) and [Ownership and concurrency](/operate/ownership/).

## Inspect provider files

Original prompts and effective requests expose ordered text and attachment references. Replaying
a batch, opening a RunView, or reading an event performs zero file reads. After you check access
to the run, call `view.HasAttachment(id)` on the replayed view. It checks the latest checkpoint,
all history entries and accepted events, including tool results and provider file references.
The check uses only metadata. An upload alone or a file ID in text does not count. Open the file
with the run's attachment store and handle read errors.
[Preview one saved file](/start/attachment-store/#preview-one-saved-file).

You can also [index files during Save](/start/attachment-store/#index-files-during-save).
Through any accepted event cursor at a batch boundary, the union of file IDs returned by
`batch.Attachments()` matches `view.HasAttachment(id)` at that cursor. Keep earlier links when a
later batch omits a file. A RunStateSnapshot alone cannot rebuild the full archive index.

To inspect the original native JSON for one model response, select its
`choice.Continuation` and call `items, err := choice.Continuation.ReadItems(ctx, files)`.
Handle the returned error. A response with inline native items performs zero file reads.
A response with referenced files reads only its own items and preserves their exact bytes.
