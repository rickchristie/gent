Suppose your worker has checked ten files. A tool checks another file and updates its
private counter. At compaction, the next model request should say `Files checked: 11`.
Give the application message a key so Gent can update it without changing the user's request.

## Submit the initial count

This example uses the [checkpointed file counters](/extend/loop-data/) from the custom
data guide. Supply the original state through `SetInitialLoopData`. Put only the fields
the model may see in the message.

{{example:refresh-task}}

The key identifies one text message in the human role. Gent saves it as application data
and sends only its text to the provider. Keep at least one unkeyed user request. Supply system
instructions on every new turn that needs them.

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
roles can use the same model.

## Run a local example

This test uses [genttest](/start/testing/) and the
[registered data factory](/extend/loop-data/#queue-private-data-for-a-worker). It makes
no provider calls.

{{example:refresh-setup}}

{{example:refresh-run}}

The first request contains `Files checked: 10`. After the tool runs, the strategy replaces
the count and summarizes the work. The next main request has four messages in order.

| Role | Content |
| --- | --- |
| System | Report the number of checked files. |
| Human, application context | Files checked: 11 |
| Human, user request | Check the next file. |
| Assistant | The formatted summary containing `Checked.` |

The accepted task still contains the initial count. Restore uses the saved replacement.
A later task can supply a new value for the same key. An omitted key stays active unless a
strategy removes it.

See [Compaction](/run/compaction/) to change the order, retain recent work or inspect tool calls.
