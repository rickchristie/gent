# Persistence compatibility fixtures

Keep the original fixture bytes when the writer, run schema, component codecs, or receipt algorithm
changes. Add a new corpus for each new representation. The current reader and Runner must pass all
historical cases. Generating the input with the current writer would hide a matching change on
both sides.

## V3 baseline

`v3.zip` contains exact v3 storage documents captured on 2026-11-25 with run schema 7. The ZIP
only bundles the fixtures. Gent receives each member's original bytes. Each line of
`batches.jsonl` is one complete Recorder.Save document. The separating newline is outside it.
The first three batches used plain tables. Subsequent batches used the default Snappy policy.

A ReAct Runner used the savepoint matrix model and managed tool, custom LoopData, and compaction.
Its task included a system instruction, an imported assistant message with binary and native
content, and a user prompt. The first managed write completed externally just before interruption.
A fresh Runner recovered it, compacted history, paused, and later finished the same turn.

| Member | Accepted position |
| --- | --- |
| `batches.jsonl` | All 11 batches, events 1 through 27 |
| `tool-ready.json` | RunStateSnapshot at event 8, before the first external write |
| `paused.json` | RunStateSnapshot at event 17, after recovery and compaction |
| `archive.json` | Complete RunView through event 17 |
| `finished.json` | RunStateSnapshot at event 27, with accepted answer `Done` |

The tests load these bytes with fresh registries, verify historical receipts and recovery behavior,
and execute with current code. Check the saved logical state and effects. A future writer can use
different output bytes. To inspect the files, use `unzip -l v3.zip` and `unzip -p v3.zip NAME`.

### Native JSON and mixed-format recovery

`v3-native-go124.json` and `v3-native-go127.json` contain the same native response saved with
v0.10.1. Go 1.24.10 and Go 1.27.3 gave its JSON field different declared type names.
`v3-go124.zip` and `v3-go127.zip` hold complete turns written by that release on those compilers.
`v4.zip` records the corresponding turn with the first content-reference writer on Go 1.24.10.

Each ZIP contains a run ID and three triples of batch, RunStateSnapshot, and RunView. A local
model accepted an imported assistant item with exact JSON bytes and returned a text answer.
The tests verify the ZIP digests, original receipts, native bytes, each replay path, and execution
of both Continue and NewTurn. Keep these files unchanged when adding a reader or a new writer.

`v3-wire-identities.json` lists the 123 registered names and 413 exported field declarations
observed with the v0.10.1 registry. The prefix `@/` expands to `github.com/rickchristie/gent/`.
The two released toolchains differed only in the name for raw JSON and its declarations in
`EncodedValue.Data` and `ProviderContinuation.Items`. Use this manifest to verify old names.

`v4-files.zip` also contains a fixed PDF task, typed image output, and native JSON response.
Only the separate fixture members hold the original files. Read the three saved positions with
an empty attachment store. Supply only the output image to read the typed answer and the exact
native response. The PDF must never be opened by these operations.
