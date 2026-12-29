Use `react.NewLoop(modelId, processor)` to choose a model role and an output processor. ReAct
calls the model, handles tools and validates answers. Bind the role in `gent.Config.Runtime`.
Keep loop policy and call options on the loop.

## Set call options

{{example:react-options}}

ReAct uses one answer candidate per request. That candidate can request several tools. Use
`gent.WithMaxTokens` to limit generation. Use schema constraints to limit a string field.
Check that the selected model supports the token and sampling controls you set.
`DefaultSamplingParams` supplies Gent's sampling defaults for that model.

## Change the reminder text

ReAct puts a length or repetition reminder inside `<system_error>` by default. Change the
presentation for both cases with one function.

{{example:react-reminder}}

The function receives the complete reminder. ReAct never inserts a fragment of the model
response or tool arguments into the repetition reminder. Return `message` unchanged to
omit the tags. Use `react.DefaultReminderWrapper` for the default behavior.
Other retries and tool replies keep their own messages.

Keep all information in the message. Configure the loop before use. Supply a deterministic
function safe for concurrent calls. A blank result stops the attempt. A replacement worker
uses the saved reminder even if it has a different wrapper.

## Bound oversized or repeated output

{{example:react-guards}}

Use `WithResponseTooLongMessage` for excessive length. Set `RecoverMessage` for repetition.
An empty `RecoverMessage` selects `agents.DefaultRecoverMessage`.

ReAct checks for repeated text within one response. It checks each native call's arguments
separately, so several tools can receive the same input. The response size limit counts the
combined bytes of assistant text and arguments. A response that fails either check cannot
start a tool. A provider refusal or failure takes precedence.

Repeated short calls across iterations can still use the entire run budget. Set
`gent.Config.Limits` to `gent.DefaultLimits()` for a 100-iteration limit per turn, or supply
your own limits. Without a limit, ReAct can keep retrying. A limit pauses the turn.

ReAct rejects a group of tool calls with duplicate IDs before any tool in that group runs.
A group with valid IDs resets the consecutive ID error count. Invalid argument JSON counts
separately under `gent.SCToolCallsInvalidArgumentsTotal`.

## Give the configured loop to the Runner

After applying the settings above:

{{example:react-runner}}

Create an execution context and call NewTurn as shown in [Hello World](/start/hello-world/).

ReAct saves prepared decisions and tool-plan progress for recovery. You do not need a custom step
enum to resume this loop. See [Custom loops](/extend/loops/) when you need another control policy.
