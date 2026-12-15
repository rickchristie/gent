Create a model, give it to the ReAct loop, and run a task. Set `OPENAI_API_KEY` and `GENT_MODEL` as
shown in [Setup](/start/setup/).

{{example:hello-world}}

`react.NewAgent` uses text output, so `answer` is a string. `Run` creates a conversation, submits
the task once and releases the execution context before returning. Check `result.Status` and
`result.TerminationReason` before using the answer as completed output.

Each `Run` starts a new conversation, even if you reuse the name. To recover unfinished work
on another worker, configure a [Recorder](/storage/save-batches/) and use
[Resume](/storage/restore/#resume-on-a-worker) with the saved state.

For [later turns in memory](/run/conversations/), call `NewExecutionContext` and `NewTurn`.
Keep the handle and release it when the conversation ends.

To add the output processor's guidance after your system messages, set
[`IncludeOutputInstructions`](/agent/tasks/#include-output-guidance) to `true` in `gent.Config`.

To send a PDF or an image, start with [Implement an AttachmentStore](/start/attachment-store/).
