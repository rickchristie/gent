`Output[T]` defines the accepted answer type. ReAct uses `TextOutput` by default. Use
`react.NewWithOutput` to select another contract. Local validation always runs, even when the
provider applies native output constraints.

To include the processor's instructions in the system prefix, set
[`IncludeOutputInstructions`](/agent/tasks/#include-output-guidance) on `gent.Config`.
JSON instructions include the schema and use input tokens. The option is off by default.

## Return a Go value

Define the answer shape:

{{example:output-type}}

Configure the loop with the existing `model`:

{{example:output-json}}

Gent infers the integer range from each Go type, including fields in nested values. An
`int8` accepts -128 through 127. In this example, `Min(0)` narrows `count` to 0 through
9223372036854775807. A wider constraint cannot expand the Go range. If no integer fits,
`NewJsonOutput` returns an error before a model call.

Gent sends the exact bounds when the endpoint supports them. For Anthropic, Gent keeps the
native JSON shape and puts the integer limits in each field description. Gent checks the
original schema locally. If the model returns 18446744073709551616 for a `uint64`, the
correction shows that value and the exact maximum of 18446744073709551615.

## Supply a JSON schema

{{example:output-schema}}

Use this `out` with `react.NewWithOutput(model, out)` and `executor.NewRunner`, as in the preceding
example. `NewTurn` returns `Answer` for both JSON output contracts.

Use an explicit schema with `json.Number` for a custom bound that a `float64` argument to
`Min` or `Max` cannot express exactly. For example, use `json.Number("9007199254740993")`.
Gent keeps the schema you supply. Go decoding also checks that the result fits your type.

Schema construction can fail before execution. Check the returned error. Do not use an invalid
schema and rely on the model to repair application configuration.

## Save a schema for a worker

The caller can save the answer contract with a job. Both `NewJsonOutput` and `NewSchemaOutput`
provide `MarshalSchema`. It returns one JSON Schema object with the original constraints, before
any changes for a provider.

{{example:output-save-schema}}

Store the returned `json.RawMessage` directly. Decoding numbers into `float64` can round an
integer limit. Keep referenced definitions in the document, for example in `$defs`.
`MarshalSchema` returns an error if the compiler used a separate file. The worker rejects
external references before it reads any file. Supply the worker's usual `config` with its
[Recorder](/storage/save-batches/) to save the answer.

{{example:output-load-schema}}

For `{"summary":"Ready","count":2}`, `NewTurn` returns the validated JSON as `json.RawMessage`.
A negative count still fails local validation. Use `NewSchemaOutputFromJSON[Answer]` if the
worker also needs the original Go decoding rules and an `Answer` result.

The document contains no Go code. If a custom validator is required, call `SetCustomValidator`
on the worker before you create the loop.

## Read a saved JSON answer

After [replay](/storage/restore/#read-accepted-outcomes), the caller can decode the worker's
`json.RawMessage` as `Answer`. You can also use `view.Checkpoint.Outcome` from a RunView.

{{example:output-read-json}}

If you kept the caller's `JsonOutput[Answer]` or `SchemaOutput[Answer]`, it already knows the
return type. This method also works when the worker saved an `Answer` directly.

{{example:output-read-typed}}

Check `err` first. A missing value returns an error. For a nullable answer, use
`output.DecodeSavedJSON[*Answer]`. A saved JSON `null` returns a nil pointer with no error.

JSON decoding rejects unknown struct fields, numeric overflow, and `null` in an integer field.
Numbers in `any` remain exact `json.Number` values. Gent uses the Go type's decoding methods.
Reading an accepted answer makes no model calls and does not apply the current schema or custom
validator again.

## Add validation

{{example:output-validator}}

Pass this `out` to `react.NewWithOutput` before creating the Runner. `NewTurn` then returns a string
that passed both the built-in checks and this validator.

A rejected candidate needs useful `Steering`. ReAct keeps the rejected candidate and correction
selected through the next main model call. Normal limits apply to this work. A validator error ends
the attempt and follows [Execution control and failures](/run/control/).

## Return images

{{example:output-image}}

Use this `out` with `react.NewWithOutput`. Give the Runner an attachment store before running the
turn. The typed answer from `NewTurn` contains the bytes in `[]gent.BinaryContent`.
`ExecutionResult.Output` contains file references for display. Check the execution result before
using the answer. [Implement an AttachmentStore](/start/attachment-store/).

`ImageOutput` returns ordered PNG or JPEG parts. It checks complete files and decoded pixel limits.
Use `SetMaxDecodedPixels(n)` with an `int` to set the limit per image. The default is 67,108,864
pixels. Zero disables the pixel limit. A negative limit is a configuration error.
It does not repair or resize images. Select a provider and model that support the requested output.

## Implement an output contract

This contract removes surrounding space. It returns matching typed and display values.

{{example:output-custom}}

Connect the custom contract to the loop:

{{example:output-custom-runner}}

Use this Runner with the context and task calls from [Hello World](/start/hello-world/).
Its accepted string and display content both have surrounding space removed.

`Configure` sets native controls. `Process` checks the candidate. `Instructions` supplies optional
guidance. Keep it free of side effects. Gent saves accepted output before publishing
`accepted_answer`. Original candidates remain in the archive, with source links to the processed
answer. Restoration reads accepted output without running the processor or validator again.
