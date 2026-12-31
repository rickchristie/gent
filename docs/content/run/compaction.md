Compaction changes the context selected for future model calls. It does not erase the original
history from stored batches. The main model keeps its system prefix separately. For an
example with tool progress, start with [Refresh context during compaction](/start/compaction/).

## Summarize older context

{{example:compaction-summary}}

The standard strategy uses a regular model call. It includes pinned work and required
corrections in their original positions. Only the main model sees recent work set aside
with `WithKeepRecent`.

Gent starts the summary request with the caller's `Task.Instructions` in order. It keeps
selected messages in their original roles, including assistant dialogue, tool calls and
replies. Files and cache hints stay with their content. The summary model sees visible
commentary even when it uses a different provider. An opaque provider continuation alone
cannot supply portable evidence. In that case Gent reports an error before the call.

An adapter can replay native reasoning with its original assistant message when the
provider, model and message content are compatible. For example, the Responses adapter
can send encrypted reasoning to a compatible model. If Gent cannot establish compatibility
or a Hook edits the messages, it uses the portable conversation. It never turns reasoning
into assistant dialogue. RunView keeps the original evidence in either case.

Claude can reject signed thinking after a change to earlier messages, instructions or tools.
For a summary on the same Claude model, Gent reuses the effective tool definitions from the
last model call in the iteration. It sets `tool_choice` to `none` so the summary cannot call
those tools. This keeps the definitions in their original order, even after recovery. Gent
also preserves native assistant messages without thinking. A tool call in one of these
messages can be part of the prefix for a later signed block.

Replacing earlier messages with a summary can still invalidate thinking in a retained exchange.
On supported models such as Haiku 5.5, Gent asks Claude to drop blocks that fail its prefix
check. This applies to both summary and main calls. An explicit binding policy takes
precedence. A positive `GenerationInfo.RawGenerationInfo["thinking_prefix_mismatches"]`
counts the mismatches Claude reported for that request. Keep important plans in visible
messages or application state. A summary can only use information the model receives.

| Input | Main model | Summary model |
| --- | --- | --- |
| Caller system instructions | Yes | Yes |
| Automatic output guidance when enabled | Yes | No |
| Native output schema when configured | Yes | No |
| Callable tools when configured | Yes | No |
| Protected groups, including required corrections | Yes, verbatim | Yes |
| Work set aside with `WithKeepRecent` | Yes, verbatim | No |
| Final user request for a handoff | No | Yes |

If a caller's system message requires a format that conflicts with summarization, move that
requirement to the output processor or use a
[custom strategy](#build-a-summary-with-public-operations). RunView preserves the effective
request for each call.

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

Each later pass reuses the whole saved message in place, including its introduction and wrapper.
A user who quotes the same text keeps it in full. The saved origin keeps summaries in
`session.ActiveSummaries` and user prompts in `session.Users`. Replay preserves the role and
text accepted at each save.

Gent checks each refresh before the summary call so a failed refresh costs no model call.
Only the next main call uses the replacement. Register each active key once. A missing
renderer, invalid text or an exceeded byte limit fails the attempt.
The optional third argument to `WithContextRefresh` sets a separate limit for that block.
Zero means no limit. Unused registrations do no work.

### Keep an unchanged prefix

Both models see the same human-role context blocks. Gent escapes the key and text.
Use stable names without secrets. If your model needs guidance about version order, put
it in your system instructions. Gent adds no explanation to the block.

| New task or refresh | Main request |
| --- | --- |
| First value A | Gent adds version 1. |
| A again, or key omitted on the next turn | The active block stays at version 1. |
| New task supplies B | Gent appends version 2 and keeps version 1 in place. |
| New task returns to A | Gent appends version 3. |
| Standard compaction | Keep the latest block. Only a change advances its version. |

Gent compares the ordered text parts exactly. It preserves the submitted message order.
If the user puts a new question before an unchanged block, the block moves after the
question with its existing version. An unchanged prefix can help a provider reuse cached
input. It cannot guarantee a cache hit. Earlier versions still use context space.

Standard summarization takes the active conversation in order, including previous summaries,
earlier prompts and all active versions of each key. It sets aside only recent work.
For example, after a failed output check, the summary model sees the rejected answer and
the correction together. The next main call still gets both messages verbatim, even if the
summary omits the correction. It also gets the refreshed context and the current request.
Use the application's current state to check write permissions and other preconditions.

## Read the summary input

The default prompt asks for the goal and constraints, decisions and approvals, actions
and results, current state and remaining work. Gent appends one user message containing
only the [summary prompt](/start/compaction/#choose-the-summary-instruction).
A caller can supply assistant dialogue in a task. That dialogue alone does not prove
that a tool ran.

Suppose three calls to the same tool return in reverse order. Gent keeps their original
call IDs. The ID connects each prepared result to the right request.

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

Read recent results after the summary. The summarizer can miss a later success or
failure because recent work stays separate. Verify uncertain writes before repeating them.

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
count. Set `Summary` to `&gent.SummaryOptions{ModelId: "summary"}`. The strategy chooses
the final prompt explicitly.

{{example:custom-summary}}

The example selects the summary source from `s.Active`. It uses the replacement and
reminder only in `Compose`. The summary sees the conversation as it stood before the edit.

The strategy owns the complete message list. Build it in three steps.

1. Select history first. `s.SummaryMessages(older)` starts with the caller's system
   instructions, applies [summary coverage](#keep-work-without-summarizing-it-twice)
   and prepares portable messages. It keeps earlier context versions in their original
   positions. Edit keyed text on the source selection before this step.
2. Edit the request as needed. For example, if the first message is a system instruction,
   use `s.Replace(messages, messages[0], gent.TextPart("Write the handoff in English."))`
   or `s.Remove(messages, messages[0])`. Both return a new list and an error. Keep all
   system messages first. Use `s.Message` to add a message with a specific role.
3. Call `s.Summarize` with that list. It sends exactly those messages in order. It adds
   no default prompt. An empty list makes no call. A model Hook can still edit the request.

A request instruction appears in the saved model call. It gets no history ID, never counts
as work covered by the summary and cannot enter `Compose`. The same rule applies to
`InsertBefore` and `InsertAfter` on a prepared request. Use the original history handles
and the returned summary to compose the next conversation.

When upgrading, use `WithPrompt` on the standard strategy. In custom strategies, move
system overrides and final prompts into the message list. `SummaryOptions` now has only
`ModelId` and `SummaryWrapper`.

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
A, B and C to `SummaryMessages`, only C enters as new work. Gent tracks source identities with
the accepted summary. Identical calls with different identities count separately. Dropping
the summary before preparation also drops its coverage. If a Hook changes the request,
Gent can send the original work again on a later pass. The standard strategy always sends
the current task and protected groups. When the main loop releases a correction, an active
summary that already covered it prevents a second copy as ordinary work.
`Summarize` applies no second filter, so a strategy
can explicitly include an exchange again after preparation.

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
Storage v6 preserves the accepted context versions across recovery.
