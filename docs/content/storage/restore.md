Register current codecs and bind current services before loading state. Gent permits changed code
and configuration when saved data remains usable. Restore does not require an identical Runner
version. For runs saved in storage v4 or later, a Gent upgrade uses the same restore procedure.
The application keeps its original bytes.
See [Storage compatibility](/storage/codecs/#upgrade-gent-with-saved-runs).

> Full batch replay and a RunStateSnapshot plus its accepted tail restore the same accepted logical
> state at the same position. Continue resumes that state. Future model output can differ.

## Replay all batches

`saved` contains complete encoded batches and their stored receipts in accepted order.
`runId` is the known non-empty run ID.

{{example:restore-batches}}

Pass the stored row receipt to check the ID and inclusive event range. A duplicate or rejected
row leaves the state unchanged. A byte-only store passes nil for the receipt. Gent still checks
the document, digest, run identity, and event sequence. After the last page, check the state cursor
against the accepted head from the same storage read.

## Load a RunStateSnapshot

`data` is the encoded capture:

{{example:restore-state}}

Apply the `tail` returned by storage:

{{example:restore-tail}}

## Prepare the context

Use a Runner with the current model, tools, recorder, subscribers, Hooks, and limits. Create it with
`executor.NewRunner(loop, config)`, using the same registration pattern as
[Save batches](/storage/save-batches/#give-the-recorder-to-the-runner):

{{example:restore-context}}

A Ready Restore transfers state ownership. Other outcomes leave the input with the caller. Restore
creates local resources. It does not run models, recover tools, or process output.

For runs with file references, give the restored Runner access to the same attachment store.
Replay reads zero files. A later model call or a typed output can need the original bytes.
[Implement an AttachmentStore](/start/attachment-store/).

## Continue the task

{{example:restore-continue}}

After a completed turn, read GetLastTurnResult or call NewTurn with a new task. Continue does not
reset counters or grant a new allowance.

## Check expected outcomes

| Operation | Outcomes to handle |
| --- | --- |
| Decode RunState | Ready, Invalid, Incompatible |
| Batch replay | Applied, Duplicate, CursorConflict, ReceiptRequired, Invalid, Incompatible |
| Restore | Ready, Invalid, Incompatible |

Use Status for the replay decision. For Invalid or Incompatible, Reason identifies the cause.
Detail supplies diagnostic text. A failed application codec returns a nil result and a wrapped
error. [Replay reasons](/reference/events-and-results/#replay-and-load-states).
An empty ID is allowed at target construction but rejected at Apply or Restore. Gent never invents
an ID to make replay fit. Do not skip a gap or assume a missing duplicate receipt proves acceptance.
