A `Task` supplies new conversation input. `Messages` must contain at least one user message. System
messages belong in `Instructions`, not in `Messages`.

## Create one user message

{{example:task-text}}

## Validate before queuing work

Use `gent.ValidateTask` if your service must reject invalid input before it creates a job.
In this example, `enqueue` saves the task for a worker.

{{example:task-validate}}

You can supply ordinary user and assistant dialogue. Gent owns tool requests, tool replies,
provider continuations and other execution evidence. It rejects these even inside cached parts.
Validation runs before the first file upload. The worker still needs the correct attachment
store, codecs and provider. `NewTurn` also checks the task.

## Submit the task

Use the `runner` and `execCtx` from [Hello World](/start/hello-world/):

{{example:task-submit}}

The task variants below use this same call. Substitute `withInstructions`, `keep`, or `clear` for
`task`. Submit the next task after the preceding execution call returns.

## Supply system instructions

{{example:task-instructions}}

Gent fixes task input when it admits the turn. The first user prompt and later prompts enter
compactable history. The main model keeps its system instructions separately.
[Standard summarization](/run/compaction/#summarize-older-context) also uses the caller's
system instructions. A custom strategy can edit the prepared summary request without
changing the system messages for the next main call.

`execCtx.Task()` can inspect the original submission after compaction. It returns file
references in their submitted positions and performs zero file reads. Configure an attachment
store before submitting file bytes. [Supply media bytes](/agent/content/#supply-media-bytes).

## Keep or clear the prefix

{{example:task-prefix}}

Set `Instructions` on every new task that needs a system prefix. Both nil and empty slices
omit caller instructions. Later model calls in the same turn use the saved prefix and selected
history. Changing the prefix can reduce provider cache reuse.

Use [keyed application messages](/start/compaction/) for current application data. Supply
at least one unkeyed user request. Both models can see each key and version. Use stable
names without secrets. Unchanged values keep their position when task order permits.
Changed values append a complete replacement. An omitted key keeps its active value.

## Include output guidance

By default, you supply the entire system prefix. To let Gent append the output processor's
instructions, set `IncludeOutputInstructions` in `gent.Config`. Here `out` is the
[JSON output processor](/agent/outputs/#return-a-go-value).

{{example:output-guidance}}

For a task with the system message “Be brief.”, the model receives that message, the JSON
instructions with the schema, then the user message. Empty output instructions add no message.
Native output controls and local validation work with either setting.

| `task.Instructions` on a new turn | System messages with the option enabled |
| --- | --- |
| `nil` | Only the current output guidance |
| A populated slice | Your new messages in order, then the current output guidance |
| An empty slice | Only the current output guidance |

`execCtx.Task()` returns your original submission. `execCtx.Instructions()` returns the saved
system prefix. A restored worker uses that exact prefix for `Continue`, even if the output
processor has changed. The next `NewTurn` uses the worker's current settings.

## Place guidance yourself

Leave the option off if you already include `out.Instructions()` in your prompt. Gent preserves
all caller messages, including identical text. With both approaches the model can receive the
same words twice. Here `out` is a `gent.Output[string]`.

{{example:output-instructions}}

[Hooks](/run/hooks/) can change effective requests. They cannot change the accepted Task.
