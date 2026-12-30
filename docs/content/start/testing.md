Import `github.com/rickchristie/gent/genttest` in your Go tests. The package runs locally.
It uses Gent's Runner, recorder contract, codecs and replay rules. It needs no provider key.

## Test GetRunView

Insert the fixture's rows into your test database. Each row contains the complete document and
the batch receipt with its inclusive event range. Store the submitted task on your run row.
This example reads 37 real saves in two [SQL pages](/start/inspect-run/#read-a-page-from-sql)
and checks the complete explorer response. The `run.Rows()` method returns `[]gent.StoredBatch`.
Your test reader can return a page from this slice directly.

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

Use `HistoryMessage` for a selected history entry and `CommonEvent` for application data.
A `ToolCall` can return content or a handled tool error. Set `Answer.Usage` to test token or
cost totals. Use `Refusal` for a provider refusal, `Stop` for a recoverable pause, and
`Scenario.Limits` to exercise a real Gent limit. A scripted `Failure` leaves its cause in
`run.Err` and keeps all earlier accepted rows.

For streaming catch-up, insert `run.Prefix(32).Rows()` and publish
`run.Suffix(31).AcceptedEvents(t)`. This redelivers the last stored batch. The client can check
duplicates by run ID and event sequence number. For provisional Live events, use a real subscriber
in your application configuration.

## Check batches saved by your worker

Read the run ID, accepted head and ordered batches from the same database transaction.
Pass a `[]gent.StoredBatch` from the [SQL reader](/start/inspect-run/#read-a-page-from-sql)
or your own reader. Use the indexed receipt columns. Building the receipt from the document
would hide an incorrect database index.

{{example:genttest-stored-batches}}

`FromStoredBatches` checks every row in order from the first save. A gap, duplicate, wrong run,
bad receipt or unreadable document fails the test. An empty slice gives a prefix at event zero.
A missing tail can still form a valid prefix, so compare `Cursor()` with the stored head.

The prefix keeps its own copy of the rows. You can use the same helpers as on a recording,
including `RunStateSnapshotJSON(t)`, `Attachments(t)` and `RunViewDisplayJSON(t)`.
For a conversation with several turns, `AcceptedTaskJSON(t)` and `Outcome(t)` refer to the
current turn. An unfinished turn with no accepted pause has no outcome.

## Find an accepted attachment

Use `Attachments(t)` to get the file references for a download test. This example selects
the PDF from the first accepted batch. A file returned by a later tool call is absent here.

{{example:genttest-attachments}}

Use `run.Attachments(t)` for the whole recording or `run.Through(t, cursor).Attachments(t)`
for an event cursor. A prefix with no files returns `nil`. Each call returns fresh references
and opens no files. The helper keeps the first reference for each file ID as it checks
instructions, history, activity and outcomes in that order.

To test a [file index](/start/attachment-store/#index-files-during-save), collect the IDs from
`batch.Attachments()` in each successful save. Compare the accumulated set with the IDs from
`run.Prefix(n).Attachments(t)` after batch `n`. A later batch can repeat an ID.

Read `AcceptedTaskJSON(t)` for the task with its original part order and repeated references.
To reuse a file across runs, set `Scenario.Files` to the same `genttest.NewAttachmentStore()`
and supply the same reference to both tasks. Each call to `Record` creates a separate store if
you omit this option. `files.Writes()` lists successful uploads. `files.Reads()` lists opened IDs.

Open one file with `run.Files.Open(ctx, ref)`. To test access to a saved file, see
[Preview one saved file](/start/attachment-store/#preview-one-saved-file).

## Read an accepted outcome

Use `Outcome(t)` to test code that receives a `*gent.Outcome`. The result comes from the
accepted batches. For example, this test reads a successful reply.

{{example:genttest-outcome}}

To test a pause, replace the answer step with `genttest.Stop{}`. For a refusal, use
`genttest.Refusal{Text: "Cannot answer."}`. Check the status and termination reason on
`outcome.Result`. Both outcomes have no typed answer, so `Text()` returns an error.
Changing the status of a successful result would leave its answer in place.

Use `StoredOutcome(t)` to insert the same outcome into a test database. Each call gives you
a fresh document and the three index fields from `PrepareSave`. This example uses SQLite.

{{example:genttest-stored-outcome}}

You can open the document with `codecs.OpenOutcome` without loading the batches. To test
damaged data, change only the document you insert. The recording stays intact.

Both helpers also work on `run.Prefix(n)` and `run.Through(t, cursor)`. They return `nil`
if that prefix has no accepted pause or completion. This includes an empty database and a
worker failure before the outcome was saved.

## Test an unusable answer

Pass `genttest.OutcomeCase(t, fault)` to the code that reads a reply. Each case reports
a successful turn and keeps its display text. Check that your application handles a failure
from `Text()` instead of using the display text as the answer.

{{example:genttest-outcome-case}}

- `genttest.MissingAnswer` omits the typed value. `Text()` returns an error.
- `genttest.UnknownAnswerCodec` lets the reader open the result. The reader lacks the codec
  that `Text()` needs to decode the answer.
- `genttest.WrongAnswerType` saves the integer `99`. `Text()` returns a type error.
- `genttest.BlankAnswer` gives you two spaces from `Text()` with no error. Use it to test
  your application's blank reply rule.

`MissingAnswer` simulates an incomplete result in memory. `OpenOutcome` rejects a stored
success without a typed value. Use `genttest.Record` for a real pause or refusal.

## Test one tool

Use `genttest.CallTool` with your application's tool chain. You need no agent or model script.
Gent checks the arguments and gives the handler a real call identity. The handler runs, so
give it test clients for external services.

The [order lookup chain](/agent/tools/#select-tools-per-run) allows only order `ABC`.
Request a different order and check the complete reply the model would receive.

{{example:genttest-call-tool}}

Supply only `Name` and `Arguments`. Empty arguments select `{}`. Invalid arguments produce a
correction without a handler call. A deprecated tool remains callable by name. A handler error
returns a `ToolResponseCallError` reply with safe guidance. A setup or dispatch failure fails
the test.

To check a tool's [private changes](/extend/loop-data/), pass a fresh instance as the
fourth argument to `genttest.CallTool(t, chain, call, data)`. Gent calls `ResetTurn`
before dispatch. Check the fields on that same instance after the call.

Use `Record` to supply a synthetic result or error. Use `NewHarness` to test tool discovery,
Hooks, worker execution or recovery with your own loop.

## Use your application loop

Keep your production loop, recorder, tools, attachment store, Hooks and limits. Supply test
responses through the Runtime. A harness has no connection to real model providers. The
application tools still run, so supply test clients for their external dependencies.

{{example:harness-roles}}

Use the same [recorded worker](/agent/outputs/#run-a-job-with-an-optional-schema) or typed
Runner as in production. After running a task, inspect the requests that reached the adapter.

{{example:harness-requests}}

Configure all responses before calling `Runtime()`. Use `h.ForModel("reviewer").ForCall("order")`
and `.Respond(...)` to match a logical operation. For concurrent calls, use a distinct stable
`ModelCall.Id` for each operation. Use either keyed scripts or a single sequential script per
role. A missing role, missing operation or exhausted script fails the call. To test provider
failure, supply `genttest.ModelError{Err: cause}` and let the application choose the next step.

Use `h.AssertModelCallOrder(t, "planner", "writer")` for sequential calls. Use
`h.AssertToolCalls(t, "lookup")`, `h.ToolCalls()` and `h.ToolReplies()` to inspect completed
tools. A scripted `ToolCall` supplies only the request. Only `Record` can supply a synthetic
tool result, history entry, stop or loop failure.

## Test worker recovery

Run your own loop and recorder. A failure after commit reproduces a lost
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
check which rows the application read.

Give a replacement harness the full script. Gent saves each script position with its response.
An accepted replay consumes no response and adds no usage. A rejected save leaves the same step
available on recovery. Each new run starts at the first response. Later turns in one run continue
from the last position. Use `h.ForModel("reviewer").At(genttest.BeforeModelCall(2))` to hold
or fail the second request for one role.

## Test structured output

Pass your application's output processor to `react.NewLoop`. Use `executor.NewRunner` with
the same controls and observations as the text worker.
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
