# Storage v6 fixtures

These files are the baseline for run schema 9. They came from local runs
with Go 1.24.10. Keep their bytes fixed. A round trip with a new writer and reader can hide
an unintended change to both. Add separate fixtures for new representations. The reader
rejects earlier storage versions before it reads the payload.

- `v6-conversation.zip` ends after a tool call and a context refresh. Restore with
  batches alone, the preceding snapshot and a tail, or the latest snapshot. Verify that
  caller-supplied assistant dialogue and refreshed data reach both models on the next pass.
- `v6-compaction.zip` contains original receipts and batches through the second summary.
  The worker keeps two complete tool exchanges beside a rolling summary and keyed message.
  Earlier and latest snapshots test the same recovery path. `TestFixedCompactionReceipts`
  continues the run and checks that only new work enters the following summaries.
- `v6.zip` contains three batches with a RunStateSnapshot and RunView at each savepoint.
  The model response keeps the exact native JSON. Tests check the receipts, duplicate
  handling, replay of each tail, Continue and NewTurn.
- `v6-section.json` is a nested section list written by Gent v0.27.0. Its original type
  and field declarations must survive decoding and encoding after removal of the renderer.
- `v6-call-options.json` is a standalone value written by Gent v0.27.0. The four retired
  fields have distinct, nonzero values. New requests use CallOptions version 2. A mixed
  archive must preserve the version 1 fields when it verifies a receipt or displays a request.
- `v6-call-options-v2.json` keeps the same model and token limit without the retired fields.
- `v6-global-task.json` is the prepared task for `Read the PDF.` with the bytes `%PDF-fixture`.
  Its UUID identifies the upload independently of the run. Dispatch verifies the original bytes.
- `v6-files.zip` records that task and a typed PNG answer. The native response contains a
  reference to the same image. Replay and inspection require no store reads. Supplying only
  the image is sufficient to read the typed result and reconstruct the exact native JSON.
- `v6-managed.zip` holds 11 batches, including an interrupted tool write, its recovery,
  compaction, a pause and completion. Snapshots 3, 10 and 11 cover the unfinished operation,
  pause and terminal result. Tests also check custom state, usage and external call counts.
- `v6-display-12.json` holds 36 batches and 144 events from 12 text turns. The display
  benchmark uses the same identities, content and timestamps for both encoders.
- `v6-components.zip` contains three batches and two RunStateSnapshots. Unchanged
  checkpoint data uses an accepted prefix. `TestFixedCheckpointComponents` checks full
  replay, each snapshot path, the finished result and receipt integrity.
- `v6-memory-task.json` and `v6-memory-outcome.json` hold the prepared task and the outcome
  from a local recorded ReAct run. Both use component version 2 with private `test.memory` data.
  The task requests `Read.` and the model returns `Accepted.`. TestFixedLoopDataDocuments runs
  the saved input and restores the standalone outcome with a separate reader.
- `v6-wire-identities.json` records built-in bindings and field declarations. The prefix
  `@/` expands to `github.com/rickchristie/gent/`. Check these on each supported Go toolchain.
