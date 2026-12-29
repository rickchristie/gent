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

Standard summarization keeps the current task intact across repeated compactions and
`Continue`. This includes the user's exact words, files and caller-supplied assistant messages. A
registered renderer can still update keyed application text. The model must have room
for the task, the system instructions and the other selected messages.

Only user prompts from **earlier turns** use the allowance. A new turn makes the previous
turn eligible at the next compaction. Zero selects the default of 32 KiB of content.
Saved origin determines eligibility. Generated corrections, tool guidance and summaries
keep their own rules even when the model sees them in the user role.

Gent keeps the newest consecutive messages that fit. If any are missing, Gent reserves
space for one complete omission notice, then works backwards. It stops at the first message
that does not fit. For example, `Do not book this visit.` takes 23 UTF-8 bytes. Gent keeps
the whole sentence in the current turn. If it is the only earlier prompt in the next turn,
an allowance of 21 bytes with `Marker: "[cut]"` leaves only the notice in its place. The
summary model receives the complete instruction on that pass. Check permission again at
the write tool.

A caption and its file stay together. Gent counts the file size from the reference without
opening it. A tool request and its replies also form one group. The default budget for
`session.Retain` is 32 KiB. Set `MaxBytes` large enough for the whole notice. Use
`RetentionPolicy.Strategy` to choose a different selection of complete groups.

| Main request after standard compaction | Source |
| --- | --- |
| System prefix | The accepted instructions for this turn |
| Prompts | Earlier prompts that fit, the current task and active keys in source order |
| Synthetic user message | Gent's introduction and the new summary of selected records |
| Protected messages | Required corrections and pinned work |
| Recent work | Complete groups from the recent window |

For a nonempty selection, `session.Summarize` returns one synthetic user message. Gent adds
an introduction and uses `compaction.DefaultSummaryWrapper` to put the model's text inside
`<prior_work_summary>` by default. Use `WithSummaryWrapper` on the standard strategy or
set `gent.SummaryOptions.SummaryWrapper` for a custom strategy. A nil option uses the default.
See the [example without tags](/start/compaction/#omit-the-summary-tags).

Each later pass reads the saved text with its original wrapper and without the introduction.
A user who quotes the same text keeps it in full. The saved origin keeps summaries in
`session.ActiveSummaries` and user prompts in `session.Users`. Replay preserves the role and
text accepted at each save.

The renderer for each active key runs in message order, before the summary call. Register
each key once. A missing renderer, invalid text or an exceeded byte limit fails the attempt.
The optional third argument to `WithContextRefresh` sets a separate limit for that block.
Zero means no limit. Unused registrations do no work.

### Keep an unchanged prefix

The main model sees a human-role block for each application message. Gent escapes the key
and text. Use stable names without secrets. Earlier blocks explain past actions. The highest
revision for a key supplies its entire current value.

| New task or refresh | Main request |
| --- | --- |
| First value A | Gent adds revision 1. |
| A again, or key omitted on the next turn | The active block stays at revision 1. |
| New task supplies B | Gent appends revision 2 and keeps revision 1 in place. |
| New task returns to A | Gent appends revision 3. |
| Standard compaction | Keep the latest block. Only a change advances its revision. |

Gent compares the ordered text parts exactly. It preserves the submitted message order.
If the user puts a new question before an unchanged block, the block moves after the
question with its existing revision. An unchanged prefix can help a provider reuse cached
input. It cannot guarantee a cache hit. Earlier revisions still use context space.

On each standard pass the summary model gets the earlier prompts, complete refreshed task
and eligible older work in source order. It sees application text marked as current data
without the key or revision. The main request keeps the prompts before the summary.
Use the application's current state to check write permissions and other preconditions.

## Read the summary input

The default prompt asks for the goal and constraints, decisions and approvals, actions
and results, current state and remaining work. Each selected record identifies its source
and whether the next agent will see it directly. A caller can supply assistant dialogue in
a task. That dialogue alone does not prove that a tool ran.

Suppose three calls to the same tool return in reverse order. Gent puts each matching
result beside its request in the summary input.

| Call ID | Tool | Requested arguments | Result |
| --- | --- | --- | --- |
| a | book | `{"property":"A"}` | Booked A |
| b | book | `{"property":"B"}` | Rejected B |
| c | book | `{"property":"C"}` | Booked C |

A match needs a unique call ID, one reply and the same tool name in one history group.
Gent marks an unmatched attempt as unknown and shows unpaired replies separately. The
summary model sees the requested arguments and the reply prepared for the agent. Check
the [accepted tool calls](#inspect-tool-calls) for the actual input and execution result.

For an exact list of active calls in the next request, use `session.ToolCalls(session.Work)` in a
[custom strategy](#inspect-tool-calls). The standard strategy lets the model
summarize the selected calls and results.

The summary can describe only part of the work. When the next agent will receive other
records separately, Gent tells the summarizer that they exist. Read recent results after
the summary and verify uncertain writes before repeating them.

## Use a sliding window

{{example:compaction-window}}

A window drops older active entries without creating an LLM summary. It can drop current task
messages too. It preserves required groups and the original archive.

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

This example omits all earlier user prompts. Gent adds the omission notice if needed.

{{example:retention-custom}}

Set it on the summarization `strategy` from the first example, before creating the Runner:

{{example:compaction-retention-use}}

Standard summarization gives the retention callback read-only handles for earlier prompts
only. Return a subset in input order. Gent checks identity, order and size. Keep external
work, writes and model calls outside the retention callback.

## Supply a strategy

A strategy receives a `*gent.CompactionSession` for one attempt. This example keeps all
active prompts and the last few work groups. Use it for conversations without keyed context.

{{example:compaction-custom}}

Select it on the same `config` before creating the Runner.

{{example:compaction-strategy-use}}

## Build a summary with public operations

This example uses the [file review task](/start/compaction/). It updates application text,
adds a reminder and keeps a window of complete work groups. Set `Recent` to a nonnegative
count. Set `Summary` to `&gent.SummaryOptions{ModelId: "summary"}` to use the standard prompts.

{{example:custom-summary}}

Set `SummaryOptions.Retained` on a local copy of the options. Supply the complete groups
you intend to keep, including the exact refreshed versions. A nil slice leaves retention
unspecified. An empty, non-nil slice says that no source records will remain. This setting
only labels the summary input. Custom prompt templates still receive the previous summary
and selected records through two `%s` placeholders.

`Compose` fixes the exact conversation order after the reserved system prefix. Gent does
not append the original task again. A Hook or a custom Loop can still change the effective
request. Inspect that request in RunView.

| Selection | Contents |
| --- | --- |
| `Active` | The current conversation in prompt order |
| `Task` | Current input and the latest active value for each key |
| `Users` | User prompts still active across turns |
| `Work` | Eligible assistant messages, tool groups and steering |
| `Protected` | Groups that every plan must preserve |
| `ActiveSummaries` | Summaries that still participate in the conversation |

A question can appear in both `Task` and `Users`. An assistant message supplied by the
caller can appear in both `Task` and `Work`. Choose each source once per request. Gent
rejects duplicate sources, conflicting edits, foreign handles and partial groups. Two
messages with the same text can have different identities.

Use `earlier, err := session.Remove(session.Users, session.Task...)` to select earlier
prompts. Use `current, err := session.Intersect(session.Users, session.Task...)` to select
current prompts. Both compare identities and keep source order. Absent and repeated targets
have no effect. A custom strategy can summarize the entire task and keep only the summary
and required groups.

`session.Get(session.Active, key)` finds all versions in selection order.
`session.GetLatest(session.Task, key)` returns the last accepted match and a boolean.
Reordering a selection cannot change which match is latest. `Replace` edits application text.
`InsertBefore` and `InsertAfter` add guidance at group boundaries. It expires at the next
standard compaction. `IsSteering` identifies injected guidance. `Split` counts groups from
the end. `InOrder` merges selections by source position.

Each operation returns independent slice slots. The handles and their parts are read-only.
Use them within the current attempt. `Info.Stats` records the counters and gauges before the
first summary call. Use `LoopData()` for read-only access to private application state.

## Keep work without summarizing it twice

The standard strategy excludes recent work from the summary input. Suppose a custom strategy
summarizes A and B but also keeps both exchanges verbatim. When it passes that summary,
A, B and C to `Summarize`, only C enters as new work. Gent tracks source identities with
the accepted summary. Identical calls with different identities count separately. Dropping
the summary also drops its coverage. If a Hook changes the summary request, Gent can send
the original work again on a later pass. A current task message always enters the standard
summary request, even when a previous summary already used it.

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

[Upgrade readers and workers together](/storage/codecs/#upgrade-gent-with-saved-runs).
Storage v6 preserves the accepted revisions across recovery.
