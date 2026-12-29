Use `react.NewLoop(modelId, processor)` to choose a model role and an output processor. ReAct
calls the model, handles tools and validates answers. Bind the role in `gent.Config.Runtime`.
Keep loop policy and call options on the loop.

## Set call options

{{example:react-options}}

Token and sampling controls must be supported by the selected provider and model. Set temperature or
top-p only when appropriate for that model. `DefaultSamplingParams` supplies Gent's model-aware
sampling defaults; it does not prove remote support.

## Change the reminder text

ReAct puts a length or repetition reminder inside `<system_error>` by default. Change the
presentation for both cases with one function.

{{example:react-reminder}}

The function receives the selected message after filtering and template substitution.
It also receives the fallback when the filter removes the repeated block. Return `message`
unchanged to omit the tags. Use `react.DefaultReminderWrapper` for the default behavior.
Other retries and tool replies keep their own messages.

Keep all information in the message. Configure the loop before use. Supply a deterministic
function safe for concurrent calls. A blank result stops the attempt. A replacement worker
uses the saved reminder even if it has a different wrapper.

## Bound oversized or repeated output

{{example:react-guards}}

Use `WithResponseTooLongMessage` to set the length reminder. Set `RecoverMessage` and
`RecoverPoisonedMessage` in `agents.RepetitionConfig` to change the two repetition messages.

## Give the configured loop to the Runner

After applying the settings above:

{{example:react-runner}}

Create an execution context and call NewTurn as shown in [Hello World](/start/hello-world/).

ReAct saves prepared decisions and tool-plan progress for recovery. You do not need a custom step
enum to resume this loop. See [Custom loops](/extend/loops/) when you need another control policy.
