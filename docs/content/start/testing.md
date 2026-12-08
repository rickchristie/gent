Import `github.com/rickchristie/gent/genttest` in your Go tests. The package runs locally.
It uses Gent's Runner, recorder contract, codecs and replay rules. It needs no provider key.

## Test GetRunView

Insert the fixture's rows into your test database. Each row contains the complete document and
the batch receipt with its inclusive event range. Store the submitted task on your run row.
This example reads 37 real saves in two SQL pages and checks the complete explorer response.

{{example:genttest-get-run-view}}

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
exact uncertain receipt, read the snapshot and tail, then resume on a fresh worker.

{{example:genttest-recover}}

A new harness starts with no worker progress in memory. Continue reads the accepted script position
from the run. `h.Calls()` shows lifecycle calls, the restored cursor and submitted task. Your store
can independently check which rows the application read. For an application-owned loop,
`h.Model(index)` supplies a local model for a scripted model step and `h.WrapRecorder(recorder)`
supplies the save controls.

## Test archive failures

Use `c := genttest.ReplayCase(t, genttest.UnknownCodec)` to get accepted prefix rows, a candidate
row, its matching reader configuration and the expected result for each target.
Seed `c.Prefix.Rows()` followed by `c.Row`, then configure your service with `c.Reader`. Check how
it handles `ApplyIncompatible` and `ApplyReasonCodecUnavailable`. Other cases cover bad receipts,
gaps, overlaps, old duplicates, damaged documents, future versions, codec limits and wrapped
application codec errors. [Replay and recovery](/storage/restore/).
