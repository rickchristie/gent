`ContentPart` values carry message input and tool results. Order matters. Keep structured data and
media as parts instead of flattening them into text.

## Combine text and data

{{example:content-parts}}

`TextPart` keeps exact authored text. JSON-looking text remains text. `Data` captures a Go value and
reports construction errors through `Build`.

## Supply media bytes

Give the Runner your file store before you create the execution context.
[Implement an AttachmentStore](/start/attachment-store/) shows both methods and the Runner setup.

Use the preceding `parts` and valid file bytes named `png`, `pdf`, `audio`, and `video`:

{{example:content-media}}

Gent writes each file before it accepts the task. A task with file bytes needs a store even when
the Runner has no Recorder. A missing store or a failed write leaves the previous task intact.
The model receives the original bytes in order. The selected adapter applies its media policy.

## Send the parts to the agent

Create an execution context on the configured Runner as shown in [Hello World](/start/hello-world/).
Pass the completed parts to the task.

{{example:content-submit}}

The selected model must support the supplied media. Check `result.Status` before using its answer.

## Read one saved file

`execCtx.Task()` returns the original text and ordered `*gent.AttachmentRef` values. History,
instructions, subscriber events, and `ExecutionResult.Output` expose the same descriptors.
Inspection performs zero file reads. A typed output that promises image bytes returns those bytes.

Use `files.Open(ctx, ref)` for one file and close its reader after use. A descriptor contains
`Id`, `SHA256`, `MIMEType`, and `SizeBytes`. Key the store by `Id`. An exact retry must succeed.
Keep the file while any retained task, batch, archive, or worker can refer to it. A hosted preview
endpoint must check access to the run and file.

Use `gent.StoreAttachment` to upload a file once. Pass its trusted reference in each authorized
task. For queued tasks with inline files, use `codecs.PrepareTask` before serialization.
[Upload and queue files](/start/attachment-store/#upload-once-and-reuse-the-file).

## Supply an image URL

This uses an example URL. Replace it with an accessible image before making a provider call.

{{example:content-url}}

Use bytes when the exact file must remain available after URL expiry or a content change.
Submit this `task` with `runner.NewTurn(execCtx, task)`, as in the preceding example.

## Request cache handling

{{example:content-cache}}

Place this `part` in the system prefix of the next task:

{{example:content-cache-task}}

A stable leading request can help cache reuse, but provider rules control the result. Compaction and
instruction replacement can change that request. Cache configuration does not alter archive duties.
