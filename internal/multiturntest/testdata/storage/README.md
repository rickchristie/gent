# Storage v5 fixtures

These files are the baseline for Gent v0.23.0, run schema 8. They came from local runs
with Go 1.24.10. Keep their bytes fixed. A round trip with a new writer and reader can hide
an unintended change to both. Add separate fixtures for new representations. The reader
rejects earlier storage versions before it reads the payload.

- `v5-legacy-compaction.zip` holds the bytes saved by Gent v0.25.0 at the first
  compaction of `Historical quarterly updates`, with a 21-byte allowance and `[cut]`.
  The writer attached the notice to the retained suffix. `TestLegacyCompaction` verifies
  full replay and two RunStateSnapshot paths, including the next compaction. It must
  separate that notice exactly once and preserve the original accepted prompt.
- `v5-compaction.zip` contains original receipts and batches through the second summary.
  The worker keeps two complete tool exchanges beside a rolling summary and keyed message.
  Earlier and latest snapshots test the same recovery path. `TestFixedCompactionReceipts`
  continues the run and checks that only new work enters the following summaries.
- `v5.zip` contains three batches with a RunStateSnapshot and RunView at each savepoint.
  An imported assistant item keeps the exact native JSON. Tests check the receipts, duplicate
  handling, replay of each tail, Continue and NewTurn.
- `v5-global-task.json` is the prepared task for `Read the PDF.` with the bytes `%PDF-fixture`.
  Its UUID identifies the upload independently of the run. Dispatch verifies the original bytes.
- `v5-files.zip` records that task and a typed PNG answer. The native response contains a
  reference to the same image. Replay and inspection require no store reads. Supplying only
  the image is sufficient to read the typed result and reconstruct the exact native JSON.
- `v5-managed.zip` holds 11 batches, including an interrupted tool write, its recovery,
  compaction, a pause and completion. Snapshots 3, 10 and 11 cover the unfinished operation,
  pause and terminal result. Tests also check custom state, usage and external call counts.
- `v5-display-12.json` holds 36 batches and 144 events from 12 text turns. The display
  benchmark uses the same identities, content and timestamps for both encoders.
- `v5-components.zip` starts with two inline batches and the second RunStateSnapshot from
  Gent v0.25.0 (`39dae535`, Go 1.24.10). A new worker continued that exact snapshot with
  unchanged 512-byte LoopData. The ZIP includes both reference batches and a standalone
  RunStateSnapshot from the first one. Check both generations of receipts with
  `TestFixedCheckpointComponents`. Keep this ZIP unchanged.
- `v5-memory-task.json` and `v5-memory-outcome.json` hold the prepared task and the outcome
  from a local recorded ReAct run. Both use component version 2 with private `test.memory` data.
  The task requests `Read.` and the model returns `Accepted.`. TestFixedLoopDataDocuments runs
  the saved input and restores the standalone outcome with a separate reader.
- `v5-wire-identities.json` records built-in bindings and field declarations. The prefix
  `@/` expands to `github.com/rickchristie/gent/`. Check these on each supported Go toolchain.
