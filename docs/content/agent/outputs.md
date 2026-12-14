`Output[T]` defines the accepted answer type. ReAct uses `TextOutput` by default. Use
`react.NewWithOutput` to select another contract. Local validation always runs, even when the
provider applies native output constraints.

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
caller-authored guidance. Gent saves accepted output before publishing `accepted_answer`. Original
candidates remain in the archive, with source links to the processed answer. Restoration reads
accepted output without running the processor or validator again.
