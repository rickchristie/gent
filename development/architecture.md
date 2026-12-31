# Gent - Go LLM Agent Framework

Gent provides explicit interfaces for custom Go agent loops and standard implementations. One
ExecutionContext represents one conversation. NewTurn adds user input to the same RunId.

## File organization

- Root `.go` files expose public interfaces, type aliases, and constructors.
- `internal/core/` implements shared state and runtime services behind those public aliases.
- `executor/` exposes the typed Runner wrapper without exposing the internal runner type.
- `agents/react/`, `models/`, `toolchain/`, `output/`, and `compaction/` implement the interfaces.
- `internal/tt/` supplies test helpers; `internal/multiturntest/` proves recovery across savepoints.

## Runner and Loop

- `Loop[T].Next` returns LAContinue or LATerminate; `Output()` defines the accepted type.
- `executor.NewRunner(loop, config)` binds common services. Models and loop policy stay on Loop.
- `NewExecutionContext(ctx, name)` creates a fresh conversation; `Restore(ctx, state)` restores
  local state.
- NewTurn and Continue return `(T, *ExecutionResult, error)` and use fresh attempt resources.
- Status is Finished, Paused, Busy, or NoActiveTurn. Stop and limits pause unfinished tasks.
- Stop requests a recoverable pause. Go context cancellation interrupts the worker. Release disposes
  of the handle and joins workers; it does not complete the task or make a terminal save.
- After clean completion or pause, reuse the handle. After interruption or error, restore accepted
  state. GetLastTurnResult returns the last completed result without execution or validation.
- Custom Next restarts at entry on restored LoopData. Its author owns safe repeated local work and
  new operation identities. Gent reuses accepted managed results for the same operation.
- ReAct saves its model response and tool-plan progress internally; no custom step enum is required.
- Archive readers use `react.Codecs()` for ReAct checkpoints. The loop also registers its declared
  output type. Tool providers and application codecs supply their own saved types.

## Task, custom data, history, and state

- Each NewTurn takes caller instructions from that task. Nil and empty slices both omit them.
  Continue uses the accepted prefix. Task.Messages requires an unkeyed user message.
  Gent admits ordinary dialogue and owns tool and provider evidence. A keyed human message
  is application data. Both models see the same escaped key, version and value. Reuse
  identical values in place when task order permits. Append changes until standard compaction.
  The summary uses the active versions in order. The next main call uses the refreshed value.
- The Runner owns each CompactionSession and accepts its plan at one checkpoint. Strategies
  select complete groups. Replacements keep source links. Summary coverage follows selected
  summaries and retained work by identity. See the [strategy](../compaction/summarization.go).
  RunView.ToolCalls reads the archive. Session queries read only the selected active records.
- Task messages enter history with their source turn. Standard summarization keeps the active
  task intact and applies the user allowance only to earlier turns. It can refresh keyed context.
  The standard strategy includes protected groups and sets aside only recent work.
  SummaryMessages prepares caller instructions, coverage and portable exchanges. The strategy
  can edit that list and append a prompt with Message. Summarize uses the complete request
  without adding, removing or reordering messages. Only delivered history can count as
  covered work. Request instructions have no history IDs. Compose takes history handles
  and the new summary. The main system prefix remains separate.
  Only the main call uses automatic output instructions, its schema and callable tools.
  The selected adapter can use compatible native reasoning in a summary. Check the stored
  model against the effective request after Hooks. Keep original provider items in history.
  Claude checks prior tool definitions as well as messages. The Anthropic adapter reuses
  the effective definitions from accepted iteration evidence with tool calls disabled.
  Hooks can change effective request input. The archive preserves the submitted task.
- LoopData embeds CheckpointState and TurnResetter. BasicLoopData is an empty default
  implementation.
- Config.NewLoopData supplies the default for a new run. Task.SetInitialLoopData freezes private
  data for the first turn. LoopDataCodec selects a trusted factory by checkpoint type and version.
  Reset fresh data before applying an initial value. Consume it before saving the admitted Task.
  Restore uses the accepted extension, with Config.NewLoopData as the fallback for a matching
  contract. Later turns keep the instance. ResetTurn must perform local assignment only.
- PrepareSave copies the root extension from the same checkpoint into a standalone outcome.
  Outcome.RestoreLoopData checks the destination contract and gives it a private buffer.
  Keep the component out of the batch's outcome and LastOutcome to preserve cross-batch reuse.
- History keeps stable absolute identities and saved origin. UpdateHistory proposes appended records
  and a complete ordered selection. Approved saves accept the state and evidence together.
- Private RunState holds compact execution state. RunView reconstructs the complete accepted
  archive.
  A compact RunStateSnapshot cannot replace earlier batches for archive reconstruction.
- RunState capture is optional replay acceleration. The Recorder sees complete checkpoint values.
  A stored batch can reference unchanged components in the last accepted checkpoint. Apply checks
  and resolves them before advancing. The capture callback returns a stable, complete state for
  that exact batch. The worker needs no older batches to load it.
- CodecRegistry validates format, integrity, and typed data. Register codecs before decoding. Apply,
  UnmarshalRunState, and Restore report expected outcomes with typed results.
  ApplyStoredBatch checks the stored bytes and optional batch.Receipt() before changing RunState
  or RunView. Use the typed status and reason. A failed application codec returns a wrapped error.
- See `docs/content/storage/history.md` for archive contracts and links to savepoints, recovery,
  retention, and ownership.

## Model and assistant content

- Model receives standard context.Context and resolved ModelCallRequest; native adapters are in
  `models/`. Managed calls go through ExecutionContext.GenerateModelStream.
- OpenAI uses Responses. Each adapter owns its native request and response mapping.
- Use native controls where supported. Unsupported media uses configured guidance; no transcoding.
- Preserve native completion, refusal, tool IDs, phases, signatures, and opaque continuation items.
- ModelCallResponse.Parts preserves ordered content and native tool requests. AssistantContent
  classifies each logical item; known candidate output is FinalAnswerCandidate until accepted.
- StreamChunk.Content uses the same item representation. Live chunks are frozen but provisional.
- Model calls do not add independent request/response savepoints. The next approved save accepts
  their evidence; interruption can repeat unsaved model work and lose unsaved usage accounting.
- Stream producers call Complete only after cleanup, including cancellation. Response waits for it.
- accepted_answer publishes complete FinalAnswer content only after the terminal save. Source IDs
  link processed output to the original model candidates; the archive retains both.
- See `docs/content/agent/models.md`, `docs/content/agent/tools.md`, and
  `docs/content/agent/outputs.md` for provider and content details.

## ToolChain and Output

- Registry, SearchChain, and JsToolChainWrapper implement native ToolChain in `toolchain/`.
- Catalog checks `gent.ToolConfig` at admission and worker startup. A `gent.ToolHandler[I, C]`
  receives the call context, execution LoopData, model input `I` and read-only settings `C`.
  Only `I` determines the model's schema. Use sequential execution for shared data changes.
  A parallel handler can overlap another call's checkpoint.
- Preserve registration order in Registry and saved selection order in Catalog. Filter deprecated
  entries without sorting. Local search lists pinned tools in registration order. This keeps
  the provider's tools array stable when rebuilding the same configuration after recovery.
- NativeTools selects definitions; PrepareCalls proposes a plan; ExecuteNext runs a managed step.
- Save effective validated input before a tool starts; accept result, prepared reply, and plan
  progress together afterward. Fresh Executed/Blocked reset call-error gauges; invalid input and
  recovery do not. Publishing call events updates the corresponding statistics.
- Tool.Recover reports Completed, NotStarted, or Unresolved. It inspects the original effect; it
  does not repeat it. The model decides later actions. Accepted recovery preparation is reused.
- SharedLocalSearch advertises search, shared execution, and pins. Current catalogs can change.
- PTC exposes run_code and saves inner effects separately. Interrupted scripts return partial
  evidence without restarting the script. Parallel plans require the chain's explicit support.
- TextOutput, ImageOutput, JsonOutput[T], and SchemaOutput[T] implement Output[T]. Instructions()
  supplies optional caller-authored guidance. Configure sets native controls; Process checks values.
- Always run local validation, then the optional custom validator. OutputResult carries Accepted,
  Value, Content, and Steering. Unexpected errors follow the Propagate, Fix, Restore, Continue rule.
- Keep a rejected candidate and correction selected through the next main model call. Corrections
  use normal limits. Terminal restoration reads accepted output without processing it again.
- The ReAct loop wraps its length and repetition reminders. The JavaScript chain wraps the final
  script text. Summarization wraps the summary body before adding the historical introduction.
  Keep each callback local to its component. Save its rendered result once. Replay and recovery
  must reuse the exact accepted text and parts, even when a replacement worker changes its settings.

## Statistics, limits, subscribers, and hooks

- GetCounter is cumulative; GetTurnCounter subtracts the accepted turn baseline. Counters increase
  only. NewTurn resets all gauges and rebuilds context-size gauges from retained state.
- Limit.Scope defaults to LimitTurn. LimitRun measures cumulative counters; gauges remain
  turn-scoped.
  Exact iteration limits use >= at completed iteration boundaries; other rules use > per update.
- Config.Limits has no hidden default. DefaultLimits returns an optional caller-selected preset.
  Check saved usage before dependent work; Continue does not reset an exhausted allowance.
- Each run owns its counters. Managed subagents are deferred until they can meet the
  [root recovery tests](../agents/standard-executor-test.md#future-subagent-recovery).
- Config.Subscribers registers bounded, ordered Accepted or explicit Live delivery. Payloads are
  concrete read-only values. A stopped subscriber reports its cursor; it does not fail execution.
- Config.Hooks supports only BeforeModelCall and BeforeToolCall. They run synchronously before input
  is frozen. A failure prevents the dependent operation and propagates to the application.
- Trace is a display projection, not recovery storage. Reconnect against the accepted archive and
  reconcile provisional Live positions. See `docs/content/observe/subscribers.md` for delivery failure
  handling.
