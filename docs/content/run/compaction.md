Compaction changes the context selected for future model calls. It does not erase the original
history from stored batches. System instructions stay outside the selection. For an example with tool
progress, start with [Refresh context during compaction](/start/compaction/).

## Summarize older context

{{example:compaction-summary}}

The generic summarizer makes a normal LLM call. Recent and pinned non-user entries can remain in
context. Native provider compaction is not part of this feature.
The summarizer receives the current system prefix as read-only context. Text includes its role;
structured data and media use attributed native attachments, including cache wrappers. The original
prefix stays unchanged. Saved request evidence shows the content sent through the model adapter.

## Retain user input

{{example:compaction-retention}}

The allowance measures content bytes, not model tokens. Zero selects the default 32 KiB allowance.
Saved origin determines eligibility. Generated corrections, tool guidance, and summaries do not
become user input merely because they have a user role.

Gent keeps the newest consecutive messages that fit. If any are missing, Gent reserves
space for one complete omission notice, then works backwards. It stops at the first message
that does not fit. For example, `Do not book this visit.` takes 23 UTF-8 bytes. With an
allowance of 21 bytes and `Marker: "[cut]"`, only the notice remains. The summary model still
receives the complete instruction on that pass. Check permission again at the write tool.

A caption and its file stay together. Gent counts the file size from the reference without
opening it. A tool request and its replies also form one group. The default budget for
`session.Retain` is 32 KiB. Set `MaxBytes` large enough for the whole notice. Use
`RetentionPolicy.Strategy` to choose a different selection of complete groups.

| Main request after standard compaction | Source |
| --- | --- |
| System prefix | The accepted instructions for this turn |
| Context and user messages | Refreshed keys and retained prompts in source order |
| Summary | The previous active summary, user input and older eligible work |
| Protected messages | Required corrections and pinned work |
| Recent work | Complete groups from the recent window |

The renderer for each active key runs in message order, before the summary call. Register
each key once. A missing renderer, invalid text or an exceeded byte limit fails the attempt.
The optional third argument to `WithContextRefresh` sets a separate limit for that block.
Zero means no limit. Unused registrations do no work.

Retention runs only at compaction boundaries. Requests can grow by appending messages between those
boundaries. This can help provider cache reuse, but it does not guarantee a hit.

## Use a sliding window

{{example:compaction-window}}

A window drops older active entries without creating an LLM summary. It preserves required contracts
and the original archive. Choose the strategy according to the context your loop needs.

## Attach the selected configuration

Use the `config` from either strategy above. Both bind the main model to `gent.DefaultModelId`.
Summarization also uses the `"summary"` role. The two roles can share an adapter.

{{example:compaction-runner}}

The Runner applies the trigger and strategy during execution. Complete all settings before creating
or restoring a context. Context creation and NewTurn are the same as in
[Hello World](/start/hello-world/).

## Supply a trigger

{{example:compaction-trigger}}

Select it on `config` before creating the Runner:

{{example:compaction-trigger-use}}

The value 4 makes a small example compact quickly. Select a larger allowance for your workload.

A trigger with mutable progress must save that progress through the required state contract. Do not
keep per-run progress in an unsaved shared strategy instance.

## Replace retention

This strategy omits explicit user messages and retains the omission notice:

{{example:retention-custom}}

Set it on the summarization `strategy` from the first example, before creating the Runner:

{{example:compaction-retention-use}}

A retention strategy receives read-only handles. Return a subset in input order. Gent
checks identity, order and size, then adds any required notice. Keep external work, writes
and model calls outside the retention callback.

## Supply a strategy

A strategy receives a `*gent.CompactionSession` for one attempt. This example keeps all
active prompts and the last few work groups. Use it for conversations without keyed context.

{{example:compaction-custom}}

Select it on the same `config` before creating the Runner.

{{example:compaction-strategy-use}}

## Build a summary with public operations

This example uses the [file review task](/start/compaction/). It updates application text,
adds a reminder and keeps a window of complete work groups. Set `Recent` to a nonnegative
count. Supply `Summary` with the model role and text format from the standard example.

{{example:custom-summary}}

`Compose` fixes the exact conversation order after the reserved system prefix. Gent does
not append the original task again. A Hook or a custom Loop can still change the effective
request. Inspect that request in RunView.

| Selection | Contents |
| --- | --- |
| `Active` | The current conversation in prompt order |
| `Task` | Active input from the current task and active keyed context |
| `Users` | User prompts still active across turns |
| `Work` | Eligible assistant messages, tool groups and steering |
| `Protected` | Groups that every plan must preserve |
| `ActiveSummaries` | Summaries that still participate in the conversation |

These selections can overlap. A question can appear in both `Task` and `Users`. An imported
tool exchange can appear in both `Task` and `Work`. Choose each source once per request.
Gent rejects duplicate sources, conflicting replacements and partial groups. Equal text in
different messages remains valid.

`Get` finds a key within a selection. `Replace` changes only application text. Use `Get`
again for the new handle. `InsertBefore` and `InsertAfter` accept content parts at group
boundaries. Insertions expire at the next standard compaction. `Remove` drops whole optional
groups. `IsSteering` identifies injected guidance. `Split` counts groups from the end.
`InOrder` merges selections by source position.

Each operation returns independent slice slots. The handles and their parts are read-only.
Use them within the current attempt. `Info.Stats` records the counters and gauges before the
first summary call. Use `LoopData()` for read-only access to private application state.

## Keep work without summarizing it twice

The standard strategy excludes recent work from the summary input. Suppose a custom strategy
summarizes A and B but also keeps both exchanges verbatim. When it passes that summary,
A, B and C to `Summarize`, only C enters as new work. Gent tracks source identities with
the accepted summary. Identical calls with different identities count separately. Dropping
the summary also drops its coverage. If a Hook changes the summary request, Gent can send
the original work again on a later pass. Coverage records delivery, not model recall.

## Inspect tool calls

Use `view.ToolCalls()` for the complete accepted archive. Use `session.ToolCalls(session.Work)`
for active exchanges. Neither query opens files or invokes a tool. Each result follows the
original call order. Use `Named("book_visit", "cancel_visit")` to select your write tools.
The application decides what an execution means for its business.

`Last()` includes pending, blocked and failed attempts. `LastExecuted()` selects the latest
accepted execution, including a completed recovery. Either returns nil when no call matches.
A pending operation has no final record. An error does not prove a write had no effect.

Use `call.Result` for the original ordered result parts. Use `call.Record.Response().Parts()`
for the prepared model reply when a record exists. `call.Record.RawArguments()` gives the
original request. Use `gent.ToolInputValue[*Input](codecs, call)` for the validated input
after Hooks. A missing input or unavailable codec returns an error. Keep diagnostics private.

### Keep the latest policy exchange

{{example:review-exchange}}

Split the remaining work into older and recent groups. Summarize only older work with
the previous summary and user prompts. Use `s.InOrder(latest, recent)` for the final work
selection. If the latest attempt was denied, this keeps the safe reply and drops the older
policy body. Check access and freshness before reusing a result. A summary or another
message can still contain earlier information.

`Exchange` rejects a call that shares its native group with another operation or unrelated
assistant content. Keep the group together or choose another policy. A call from a different
session or the archive cannot be moved into this plan.

## Recover after interruption

The Runner saves refreshed messages, summary, selection, statistics and trigger state together.
Before acceptance, rendering and summary work can repeat. After acceptance, Restore and
Continue reuse the saved selection. Recover from [recorded batches or a RunStateSnapshot
and its tail](/storage/restore/). The original task, previous versions and source links
remain available in the archive.

When you [upgrade a worker](/storage/codecs/#upgrade-gent-with-saved-runs), an older v5
summary can lack coverage information. Gent then sends the selected work again. This
preserves evidence when the worker cannot tell what the old summarizer received. A saved
user message that an older worker had shortened stays as saved. Gent never reloads the
omitted text from the archive during compaction.
