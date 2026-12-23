# Persistence compatibility fixtures

Keep the original fixture bytes when the writer, run schema, component codecs, or receipt algorithm
changes. The compatibility corpus starts with `v4.zip` and `v4-files.zip`. Add fixed inputs for
each later representation. Test each supported writer's files with the current reader and Runner.
Generating the input with the current writer would hide a matching change on both sides.

## V4 recovery fixtures

`v4.zip` holds the run ID and three triples of SaveBatch, RunStateSnapshot, and RunView from
the first content-reference writer. A local model accepted an imported assistant item with exact
native JSON and returned a text answer. Current tests verify the fixed ZIP digest, original
receipts, duplicate and tail replay, Continue, and NewTurn.

`v4-imported-native.zip` holds five unchanged v4 documents from Gent v0.11.0
(`ea39a0d7ae4deabbf893aed97e1751e65de93a6c`). The released writer resumed an imported
conversation, retained its opaque native JSON component, and paused it. The ZIP contains the
snapshots and views before and after the pause, and its accepted batch. Tests check the original
receipt, task bytes, Continue, and NewTurn with the same saved files on both Go toolchains.

`v4-files.zip` holds a fixed PDF task, a typed image result, and a native JSON response. Only
separate fixture members hold the original files. Tests replay the archive with an empty file
store and then supply only the output image for its typed answer and native response.

`v4-global-task.json` holds the first UUID-based attachment representation. It was prepared with
`CodecRegistry.PrepareTask`, the prompt "Read the PDF." and the bytes `%PDF-fixture`. Verify the
UUID, digest and original bytes at dispatch. Load it alongside the older PDF from `v4-files.zip`
to check both layouts in a single document.

`v4-managed.zip` contains the 11 batches of a Gent v0.11.0 ReAct run. The local tool wrote once
before interruption. Recovery inspected that write, compaction saved the summary, and Continue
finished the turn after a pause. The three captured states are from the tool-ready, paused, and
terminal savepoints. Test the saved custom data and external call count on each restore path.

`v4-display-12.json` holds the original twelve-turn text archive used for the explorer size
comparison. Its 36 batches contain 84 events. `BenchmarkRunViewDisplay` reads its original bytes
so the ordinary JSON encoder and display v1 see the same timestamps, receipts, and content.

`wire-identities.json` records built-in bindings and declared fields from Gent v0.11.0 on Go
1.24.10. The prefix `@/` expands to `github.com/rickchristie/gent/`. It detects accidental
changes to names independently of the Go toolchain. Keep these files unchanged when adding readers.
