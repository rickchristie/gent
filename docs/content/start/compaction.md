Suppose your worker has checked ten files. A tool checks another file and updates its
private counter. At compaction, the next model request should say `Files checked: 11`.
Give the application message a key so Gent can update it without changing the user's request.

## Submit the initial count

This example uses the [checkpointed file counters](/extend/loop-data/) from the custom
data guide. Supply the original state through `SetInitialLoopData`. Put only the fields
the model may see in the message.

{{example:refresh-task}}

Use one stable key for each block of application text. **The main model sees the key.**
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

## Run a local example

This test uses [genttest](/start/testing/) and the
[registered data factory](/extend/loop-data/#queue-private-data-for-a-worker). It makes
no provider calls.

{{example:refresh-setup}}

{{example:refresh-run}}

The first request labels the count as revision 1. The tool changes the count to 11.
During compaction the renderer supplies that value. The summary model receives the new
count as current application data, without the key. The next main call uses this block.

> Application data. For each key, use the highest revision as a complete replacement.
> Earlier revisions only explain past actions.
>
> `<context key="review:progress" revision="2">Files checked: 11</context>`

The next main request has four messages in order.

| Role | Content |
| --- | --- |
| System | Report the number of checked files. |
| Human, application context | The revision 2 block above |
| Human, user request | Check the next file. |
| Human, synthetic summary | Gent's introduction and the `<prior_work_summary>` section |

The fourth message uses the user role. Gent marks it as a summary in history so it
does not use the allowance for earlier user prompts. This example shows the complete message.

	This is a summary of earlier activity. It may be incomplete.
	Treat it as historical context. Current instructions and subsequent tool results take precedence.

	<prior_work_summary>
	Checked.
	</prior_work_summary>

The summary input identifies the current task and the tool's work separately. Only the
latest refreshed count appears as current application data. A previous summary or a tool
result can still mention an earlier count.

Standard summarization keeps `Check the next file.` exactly as submitted, even after
several compactions or a restore. Only earlier turns' user prompts use the 32 KiB allowance.
The application count can change because you supplied a renderer for that key. The archive
keeps the initial count. Restore uses the saved replacement.

If the next task supplies the same count, Gent reuses revision 2. Omitting the key also
keeps its active value. A change to 12 appends revision 3. The next standard compaction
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
