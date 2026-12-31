Suppose your worker has checked ten files. A tool checks another file and updates its
private counter. After compaction, the next main request should say `Files checked: 11`.
Give the application message a key so Gent can update it without changing the user's request.

## Submit the initial count

This example uses the [checkpointed file counters](/extend/loop-data/) from the custom
data guide. Supply the original state through `SetInitialLoopData`. Put only the fields
the model may see in the message.

{{example:refresh-task}}

Use one stable key for each block of application text. **Both models see the key.**
Choose a name such as `review:progress`. Keep secrets and private identifiers out of it.
Supply at least one unkeyed user request. Include system instructions on every turn that
needs them.

## Read the updated count

The [tool](/extend/loop-data/#change-private-data-in-a-tool) increments the counter.
At compaction, the renderer reads that counter. It can also read `in.CurrentText` and the
statistics in `in.Info`. Treat those inputs as read-only. A worker can repeat a renderer
after a failed save, so keep external writes out of it.

{{example:refresh-renderer}}

## Select the trigger and strategy

{{example:refresh-config}}

One iteration makes the change easy to see. In production, select a threshold that suits
your model and workload. Bind the main and summary model roles in the same Runtime. Both
roles can use the same model. Pass only the summary model role to `NewSummarization`.
Gent adds the introduction and section tags after the model returns its answer.

## Choose the summary instruction

The standard strategy uses a built-in handoff prompt. To focus the summary on file checks,
set the complete instruction with `WithPrompt`. Keep the same trigger and refresh callback.

{{example:summary-prompt}}

Gent treats percent signs literally. You do not need placeholders for the conversation
or the previous summary. An empty string selects the default.

For full control, a [custom strategy](/run/compaction/#build-a-summary-with-public-operations)
calls `session.SummaryMessages(older)`, edits the system messages if needed and appends
the prompt with `session.Message`. Pass that list to `session.Summarize`. It sends the
messages in the supplied order and adds nothing. `gent.SummaryOptions` selects the model
and an optional wrapper for the answer.

## Run a local example

This test uses [genttest](/start/testing/) and the
[registered data factory](/extend/loop-data/#queue-private-data-for-a-worker). It makes
no provider calls.

{{example:refresh-setup}}

{{example:refresh-run}}

The first main call uses version 1. The tool raises the count to 11. The summary call keeps
the original count beside the request that used it. Gent adds the tool exchange and one final
user prompt. The provider can group the replies according to its protocol.

| Role | Content |
| --- | --- |
| System | Report the number of checked files. |
| Human, context | `<context key="review:progress" version="1">Files checked: 10</context>` |
| Human, user request | Check the next file. |
| Assistant | The original `mark_checked` call with its arguments and ID |
| Tool | The prepared reply with the same call ID |
| Human, summary request | The summary prompt alone |

Only the main agent gets automatic output guidance, its response schema and callable tools.
The summary model sees assistant commentary. Its adapter can also replay
[compatible native reasoning](/run/compaction/#summarize-older-context).
The renderer reads the updated count. Its replacement appears in the next main request.

| Role | Content |
| --- | --- |
| System | Report the number of checked files. |
| Human, context | `<context key="review:progress" version="2">Files checked: 11</context>` |
| Human, user request | Check the next file. |
| Human, synthetic summary | Gent's introduction and the `<prior_work_summary>` section |

The fourth message uses the user role. Gent marks it as a summary in history so it
does not use the allowance for earlier user prompts. This example shows the complete message.

	This is a summary of earlier activity. It may be incomplete.
	Treat it as historical context. Current instructions and subsequent tool results take precedence.

	<prior_work_summary>
	Checked.
	</prior_work_summary>

If compaction runs again, the summary model sees version 2 and the saved summary in place.
`WithKeepRecent(n)` keeps the last `n` groups of agent work outside the summary input.
The next main call receives them after the summary. Both models see protected messages,
such as a rejected answer and the instruction to correct it. The next main call gets
the exact correction even when the summary leaves it out.

Standard summarization keeps `Check the next file.` exactly as submitted, even after
several compactions or a restore. Only earlier turns' user prompts use the 32 KiB allowance.
The application count can change because you supplied a renderer for that key. The archive
keeps the initial count. Restore uses the saved replacement.

If the next task supplies the same count, Gent reuses version 2. Omitting the key also
keeps its active value. A change to 12 appends version 3. The next standard compaction
keeps one current value. Check the actual count in your application before a write.

## Omit the summary tags

To keep the summary text without the default tags, change the strategy before you create
the Runner. Keep the same trigger and context refresh.

{{example:summary-wrapper}}

For the example above, the fourth message now ends with `Checked.` on its own line.
Gent still adds the historical context introduction. The function receives the complete
summary before that introduction. It can also add a heading or other delimiters.

Use a deterministic function safe for concurrent calls. Keep the information in the summary.
An empty or whitespace-only result stops the attempt. A replacement worker reuses each
accepted message exactly as saved.

See [Compaction](/run/compaction/) to change the order, retain recent work or inspect tool calls.
