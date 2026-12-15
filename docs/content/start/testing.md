Import `github.com/rickchristie/gent/genttest` in your Go tests. The package runs locally.
It uses Gent's Runner, recorder contract, codecs and replay rules. It needs no provider key.

## Test GetRunView

Insert the fixture's rows into your test database. Each row contains the complete document and
the batch receipt with its inclusive event range. Store the submitted task on your run row.
This example reads 37 real saves in two [SQL pages](/start/inspect-run/#read-a-page-from-sql)
and checks the complete explorer response. `genttest.Row` is an alias for `gent.StoredBatch`,
so your test reader can return a page directly from `run.Rows()`.

{{example:genttest-get-run-view}}

Use `row.Batch(t, codecs)` to inspect or change one decoded batch in a test. Each call returns a
fresh value. The helper fails the test if it cannot decode the document. It leaves the indexed
receipt unchecked so you can compare it with the document. Use `ApplyStoredBatch` for replay.

{{example:genttest-batch}}

Use `run.Prefix(0)` for an application row with no accepted Gent state. Leave the application's
Gent run ID unbound until its first commit. `run.Prefix(32)` gives the archive after 32 batches.
Use `run.Through(t, cursor)` for a stored event number at the end of a batch. On either prefix,
`RunStateSnapshotJSON(t)` supplies snapshot bytes and `RunView(t)` supplies an independent archive.
An unfinished prefix also represents a worker that exited after its last save. Store just its rows
or add the snapshot to test either recovery path.

Read `AcceptedTaskJSON(t)` for the task with attachment references. Open one file with
`run.Files.Open(ctx, ref)`. Inspecting a prefix does not open a file.

Use `HistoryMessage` for a selected history entry and `CommonEvent` for application data.
A `ToolCall` can return content or a handled tool error. Set `Answer.Usage` to test token or
cost totals. Use `Refusal` for a provider refusal, `Stop` for a recoverable pause, and
`Scenario.Limits` to exercise a real Gent limit. A scripted `Failure` leaves its cause in
`run.Err` and keeps all earlier accepted rows.

For streaming catch-up, insert `run.Prefix(32).Rows()` and publish
`run.Suffix(31).AcceptedEvents(t)`. This redelivers the last stored batch. The client can check
duplicates by run ID and event sequence number. For provisional Live events, use a real subscriber
on a harness Runner.

## Test worker recovery

Run your own recorder with a scripted loop. A failure after commit reproduces a lost
acknowledgement. A failure at `BeforeSave(1)` leaves the database empty.
`BeforeNewTurn(1)` fails before admission. Use `Hold()` and `gate.Wait(ctx)` with a timeout
to inspect the database or send Stop while the worker is at a known operation.

{{example:genttest-lose-ack}}

The example recorder stores its first RunStateSnapshot and all complete batches. Reconcile the
exact uncertain receipt. `LoadRunState` checks the snapshot and replays the second batch.
Then resume on a fresh worker.

{{example:genttest-recover}}

A new harness starts with no worker progress in memory. `Run` records one `NewTurnCall`.
`Resume` records `RestoreCall` and, after a successful restore, `ContinueCall`. Check
`replacement.Calls()` for the accepted cursor and original task. Your store can independently
check which rows the application read. For an application-owned loop,
`h.Model(index)` supplies a local model for a scripted model step and `h.WrapRecorder(recorder)`
supplies the save controls.

## Test structured output

Pass your application's output processor to `genttest.RunnerWithOutput`. The returned
`*executor.Runner[T]` uses the same controls and observations as the text worker.
This example rejects a string where the schema requires a boolean. Gent saves the correction
and uses the next scripted answer. A replacement worker can resume from that saved step.

{{example:genttest-typed}}

## Test archive failures

Use `c := genttest.ReplayCase(t, genttest.UnknownCodec)` to get accepted prefix rows, a candidate
row, its matching reader configuration and the expected result for each target.
Seed `c.Prefix.Rows()` followed by `c.Row`, then configure your service with `c.Reader`. Check how
it handles `errors.Is(err, gent.ErrIncompatibleCodec)`. For a single `ApplyStoredBatch` call,
check `ApplyIncompatible` and `ApplyReasonCodecUnavailable`. Other cases cover bad receipts,
gaps, overlaps, old duplicates, damaged documents, future versions, codec limits and wrapped
application codec errors. [Replay and recovery](/storage/restore/).

For a database test, set `fault` to `genttest.ReceiptStartMismatch`, `genttest.ReceiptEndMismatch`
or `genttest.ReceiptIDMismatch`. The indexed start stays positive and at or before the indexed end.
Use `c.AcceptedCursor` for the run head. Use `c.Prefix.Cursor()` for the position before applying
the candidate. `c.OriginalReceipt` gives the candidate receipt before the fault.

{{example:genttest-receipt}}

For each of the three receipt faults, check `errors.Is(err, gent.ErrReceiptMismatch)`.
