Tools let the model request work from your application. Define a tool, register it, and pass the
chain to the Runner. `model` is already configured in the first example.

## Add a tool

{{example:tools-add}}

Execution is the same as [Hello World](/start/hello-world/). Use a task such as `Use add to
calculate 19 + 23.` Gent derives the input schema from `AddInput` and checks the model's arguments
before calling the function.

## Use private run data

Tool handlers now take `gent.LoopData` immediately after `context.Context`. When upgrading
from v0.25.0, add `_ gent.LoopData` to stateless handlers in `DefineTool`, `ToolSpec.Bind`,
catalogs and custom `Tool.Call` methods. Direct calls must pass the data as the second
argument. The `Recover` signature stays the same.

Use `data gent.LoopData` to
[update private progress](/extend/loop-data/#change-private-data-in-a-tool).
Gent passes the run's actual instance and the usual per-call context with its deadline,
cancellation, values and tool identity. Only the typed input defines the model arguments.
Keep execution data out of shared handler fields. Independent runs can use one definition
at the same time.

ReAct executes the ordinary tool plan in order. For each managed call, Gent accepts the
result, plan position and current data together. Finish edits before returning. A handled
tool failure can also reach a checkpoint. Validate first and apply changes only on success.
If a worker stops before acceptance, recovery uses the previous saved data and the tool's
existing recovery procedure. Private edits cannot guarantee an external effect occurred.

Use sequential calls for shared changes. In particular, keep these tools out of
`tool.parallelCall`. A parallel handler can overlap another call and its checkpoint.
Even a lock around each edit cannot make two separate tool completions one transaction.

## Keep tool order stable

Register tools in the same order on every worker. If the source is a Go map, sort its keys
before building the selection. A registry preserves registration order. A catalog preserves
the caller's saved selection order. Both omit deprecated entries from the advertised list.
The local search chain lists search and execution first, then pinned tools in registration
order. The JavaScript wrapper appends `run_code` when it also advertises direct calls.

This keeps tool order stable across worker replacement and later turns. Changing a selection,
description, schema or request Hook can still change the provider input. OpenAI Responses
can move the output schema into the description when a retained reply has plain text or
multiple parts. That preserves the reply. A stable tool list alone cannot guarantee a cache hit.

## Use a service method

`service.Lookup` is an application method with the typed tool-call signature. This example uses
`Build` so invalid setup can be reported to the application.

{{example:tools-method}}

Add this `tool` with `chain.RegisterTool(tool)` on the chain from the first example. The guidance
and error-handling variants below use the same registration.

Use `MustBuild` for a fixed definition when invalid setup must stop startup. Configure a tool before
sharing it between runs. Its handler must support concurrent calls if those runs can overlap.

## Bind a tool for one worker

Use `DefineToolSpec` to read saved calls before a worker selects its tools. The
[order lookup specification](/storage/codecs/#keep-tool-inputs-readable-after-a-move)
defines `lookup` and `codecs`. Bind the service and create the loop only on workers that use it.

{{example:tool-bind}}

Each worker can bind its own service. Binding keeps the checked schemas and codec names.
Registering the specification alone lets an archive reader decode the input. It does not
advertise the tool or supply an implementation of `Recover`. Keep a recovery handler under
the saved tool name while interrupted calls can still need it.

If the handler is always available, use `DefineTool` with `InputCodec`. Both the registry and
the search chain register this name when they configure the tool.

## Select tools per run

Use `toolchain.Catalog` when callers use different tools or access rules. Suppose the caller
allows access to order `ABC`. The model can request an order ID through this input.

{{example:lookup-input}}

Only the application selects the permitted order. Use an ID that the caller is authorized to
read. Implement `gent.ToolConfig` on the settings. Keep `Validate` read-only and safe to repeat.

{{example:lookup-config}}

The handler receives the model's input and the application's settings separately. Only
`lookupInput` appears in the model's schema. For `ABC` the service runs. For `XYZ` the model
gets a blocked response.

{{example:lookup-handler}}

### Register once at startup

Create the catalog in each process. Here `service` is the order service from the earlier
example. The specification compiles the input schema once. Go infers both types in
`gent.ToolHandler[I, C]` from the specification and the method.

{{example:lookup-catalog}}

[Register ReAct checkpoints](/start/inspect-run/#register-react-checkpoints) and the whole
catalog before reading saved calls. Use the resulting `codecs` on the worker. This keeps
[saved tool inputs](/storage/codecs/#keep-tool-inputs-readable-after-a-move) readable even
when the worker no longer offers a tool. An archive reader needs no model or output processor.

### Save the caller's selection

Call `Encode` before starting a run. It calls `Validate` on each configuration and preserves
the caller's order. Unknown tools, duplicate IDs and incorrect configuration types fail.

{{example:lookup-select}}

For a tool with no application settings, use `gent.BasicToolConfig` as the handler's fourth
parameter and select it with a value such as `gent.BasicToolConfig{Id: "clock"}`.

Use concrete settings that read back as the same Go value. Gent checks this with
`reflect.DeepEqual`. For example, if an empty list denies access and a nil list means
inherit, `omitempty` can change permissions. Gent rejects that selection. Keep services,
credentials and other process resources on the handler's receiver. Use typed numbers or
`json.Number` for numeric settings.

Store `saved` alongside the run in application storage. In this example, `json.Marshal(saved)`
produces `[{"Id":"lookup_order","Config":{"orderId":"ABC"}}]`.

### Bind on the worker

Load the list into `[]*toolchain.SavedTool`. Build a separate chain for each run.

{{example:lookup-chain}}

`Build` decodes fresh settings and calls `Validate` again before binding handlers. Struct
fields must use their exact JSON names. Unknown fields and duplicate keys fail. This prevents
an older worker from ignoring a new access rule. Keep the catalog read-only after startup.
Handlers can run concurrently. Treat the settings as read-only within a run. An empty list
gives a nil tool chain.

| Selection | Listed for model | Callable by name | Saved input readable |
| --- | --- | --- | --- |
| Active | Yes | Yes | Yes |
| Deprecated | No | Yes | Yes |
| Omitted, still in catalog | No | No | Yes |

Set `Deprecated: true` to hide the tool for one run. **Omit the tool to disable calls.**
The application can change the selection before resuming a run. Keep a compatible
[recovery handler](/storage/tool-recovery/) on the specification while unfinished calls need
it. Check permissions in that handler too.

Use [genttest.CallTool](/start/testing/#test-one-tool) to check the reply for a permitted or
blocked order directly on the chain returned by `Build`.

### Upgrade a v0.18.0 catalog

Replace `toolchain.ToolConfig` with `gent.ToolConfig`. Move each validation callback to
`Validate() error` on its configuration. Pass the handler directly to `RegisterTool` and
accept the configuration as its fourth parameter. Keep the same tool names, JSON fields
and input codec identities. Existing saved selections and runs need no migration.

## Return data and guidance

Inside a tool handler, return the computed `sum` as structured data:

{{example:tools-data}}

`ToolExecuted` means a normal tool response. The returned domain data determines business success.
`Instructions` supplies additional model guidance and is included once in the prepared reply.

## Block an action

After your application determines that approval is absent, return before performing the action:

{{example:tools-blocked}}

`Policy` on a tool definition supplies model guidance. It does not enforce approval or
authorization. Keep those checks in your handler. A blocked action does not end the agent run.

## Reject domain input

Use this result when input passes its schema but fails a domain rule:

{{example:tools-invalid}}

## Report an unexpected error

{{example:tools-error}}

Do not return both a response and an error. Gent keeps raw errors and rejected returns in private
diagnostic evidence. Safe guidance goes to the model. This error ends the tool operation, not the
agent run. See [Tool recovery](/storage/tool-recovery/) for uncertain external effects.

## Add usage guidance

Use the existing application service:

{{example:tools-policy}}
