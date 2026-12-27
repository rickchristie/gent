package gent

import (
	"context"
	"fmt"
	"reflect"
	"regexp"

	"github.com/rickchristie/gent/schema"
)

// ToolBuilder prepares a tool before registration. Setters transfer ownership of retained values.
// A builder is for setup in one goroutine; built tools can be shared between runs.
type ToolBuilder[I any] = definitionBuilder[I, Tool[I]]

// ToolSpecBuilder prepares a reusable definition without a call handler.
type ToolSpecBuilder[I any] = definitionBuilder[I, *ToolSpec[I]]

// Callers use the same setters and checks whether they bind the handler now or at run time.
// The result type keeps an unbound specification out of code that expects a callable Tool.
type definitionBuilder[I, R any] struct {
	tool          ToolSpec[I]
	finish        func(*ToolSpec[I]) R
	fields        []*schema.FieldBuilder
	parameters    map[string]any
	parametersSet bool
	outputType    reflect.Type
	outputError   error
}

// DefineTool starts a tool definition. The function can be a bound method on a service.
// Use Build to check the definition, or MustBuild for fixed application configuration.
func DefineTool[I any](
	name string, call func(context.Context, LoopData, I) (*ToolExecutionResponse, error),
) *ToolBuilder[I] {
	b := &ToolBuilder[I]{tool: ToolSpec[I]{name: name}}
	if call != nil {
		b.finish = func(spec *ToolSpec[I]) Tool[I] { return spec.Bind(call) }
	}
	return b
}

// DefineToolSpec separates the saved input type and model definition from the call handler.
func DefineToolSpec[I any](name string) *ToolSpecBuilder[I] {
	return &ToolSpecBuilder[I]{tool: ToolSpec[I]{name: name},
		finish: func(spec *ToolSpec[I]) *ToolSpec[I] { return spec }}
}

// Description explains when to call the tool. The model receives it with the parameter schema.
func (b *definitionBuilder[I, R]) Description(value string) *definitionBuilder[I, R] {
	b.tool.description = value
	return b
}

// Parameters adds constraints to inferred fields. It cannot be mixed with ParameterSchema.
func (b *definitionBuilder[I, R]) Parameters(
	fields ...*schema.FieldBuilder,
) *definitionBuilder[I, R] {
	b.fields = append(b.fields, fields...)
	return b
}

// ParameterSchema replaces inference with a complete JSON Schema. Nil omits schema constraints.
// Prefer an inferred struct{} input for a tool that must receive no arguments.
func (b *definitionBuilder[I, R]) ParameterSchema(value map[string]any) *definitionBuilder[I, R] {
	b.parameters, b.parametersSet = value, true
	return b
}

// OutputSchema sets optional domain-data guidance. Nil omits it. The last schema setter wins.
// It does not validate results. Tool.Call remains responsible for its output, including dynamic
// or custom JSON types.
func (b *definitionBuilder[I, R]) OutputSchema(value map[string]any) *definitionBuilder[I, R] {
	b.tool.output, b.outputType, b.outputError = value, nil, nil
	return b
}

// Strict asks the model provider to enforce the parameter schema. Gent validates supplied schemas
// locally. The provider must support strict tools and the schema keywords that you select.
func (b *definitionBuilder[I, R]) Strict(value bool) *definitionBuilder[I, R] {
	b.tool.strict = value
	return b
}

// Policy adds caller-authored usage guidance to the model definition. It does not enforce access.
func (b *definitionBuilder[I, R]) Policy(value string) *definitionBuilder[I, R] {
	b.tool.policy = value
	return b
}

// Domain groups tools for discovery, for example "shipping". It does not change execution.
func (b *definitionBuilder[I, R]) Domain(value string) *definitionBuilder[I, R] {
	b.tool.domain = value
	return b
}

// Categories supplies discovery labels. Keep them stable and specific to the tool's purpose.
func (b *definitionBuilder[I, R]) Categories(values ...string) *definitionBuilder[I, R] {
	b.tool.categories = values
	return b
}

// Keywords supplies terms that callers are likely to use when searching for this tool.
func (b *definitionBuilder[I, R]) Keywords(values ...string) *definitionBuilder[I, R] {
	b.tool.keywords = values
	return b
}

// SyntheticQueries supplies example requests for search indexing. These are not execution rules.
func (b *definitionBuilder[I, R]) SyntheticQueries(values ...string) *definitionBuilder[I, R] {
	b.tool.queries = values
	return b
}

// Recovery sets a repeatable inspection handler. Without one, unfinished calls receive safe
// recovery-error guidance. No recovery report authorizes automatic execution.
func (b *definitionBuilder[I, R]) Recovery(handler ToolRecoveryFunc[I]) *definitionBuilder[I, R] {
	b.tool.recover = handler
	return b
}

var toolNamePattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// Build checks the name, callback, parameter schema, and optional output-schema declaration.
// Schema declaration errors are setup errors. No runtime domain output validation is installed.
func (b *definitionBuilder[I, R]) Build() (R, error) {
	spec, err := b.buildSpec()
	if err != nil {
		var zero R
		return zero, err
	}
	return b.finish(spec), nil
}

func (b *definitionBuilder[I, R]) buildSpec() (*ToolSpec[I], error) {
	if !toolNamePattern.MatchString(b.tool.name) {
		return nil, fmt.Errorf("invalid tool name %q: use 1 to 64 letters, digits, _ or -", b.tool.name)
	}
	if b.finish == nil {
		return nil, fmt.Errorf("tool %q: call handler is required", b.tool.name)
	}
	if b.parametersSet && len(b.fields) != 0 {
		return nil, fmt.Errorf("tool %q: Parameters and ParameterSchema cannot be combined", b.tool.name)
	}
	tool := b.tool
	if err := tool.input.check(reflect.TypeFor[I]()); err != nil {
		return nil, fmt.Errorf("tool %q input: %w", tool.name, err)
	}
	var err error
	parameters := b.parameters
	if !b.parametersSet {
		input := reflect.TypeFor[I]()
		for input.Kind() == reflect.Pointer {
			input = input.Elem()
		}
		if input.Kind() != reflect.Struct {
			return nil, fmt.Errorf("tool %q: non-struct input needs ParameterSchema", tool.name)
		}
		parameters, err = schema.FromType(input)
		if err != nil {
			return nil, fmt.Errorf("tool %q parameters: %w", tool.name, err)
		}
		if err := schema.ApplyFields(parameters, b.fields); err != nil {
			return nil, fmt.Errorf("tool %q parameters: %w", tool.name, err)
		}
	}
	if b.outputError != nil {
		return nil, b.outputError
	}
	if b.outputType != nil {
		tool.output, err = schema.FromOutputType(b.outputType)
		if err != nil {
			return nil, fmt.Errorf("tool %q output: %w", tool.name, err)
		}
	}
	tool.parameters, err = schema.Compile(parameters)
	if err != nil {
		return nil, fmt.Errorf("tool %q parameters: %w", tool.name, err)
	}
	if tool.parameters != nil && tool.parameters.Raw()["type"] != "object" {
		return nil, fmt.Errorf("tool %q: parameter schema must have type object", tool.name)
	}
	output, err := schema.Compile(tool.output)
	if err != nil {
		return nil, fmt.Errorf("tool %q output: %w", tool.name, err)
	}
	// Output is guidance only. Keep the normalized tree with its exact numbers. Only the
	// input needs a compiled validator when a worker binds the tool.
	tool.output = output.Raw()
	return &tool, nil
}

// MustBuild is for definitions fixed in application code. Use Build for user configuration.
func (b *definitionBuilder[I, R]) MustBuild() R {
	tool, err := b.Build()
	if err != nil {
		panic(err)
	}
	return tool
}

// ToolSpec describes a tool before a worker supplies its handler. A specification is read-only
// after Build. Register it even when the current worker does not offer the tool.
type ToolSpec[I any] struct {
	name, description, policy, domain string
	categories, keywords, queries     []string
	parameters                        *schema.Schema
	output                            map[string]any
	strict                            bool
	input                             *codecIdentity
	errorInstructions                 string
	recover                           ToolRecoveryFunc[I]
}

func (t *ToolSpec[I]) Name() string               { return t.name }
func (t *ToolSpec[I]) Description() string        { return t.description }
func (t *ToolSpec[I]) Policy() string             { return t.policy }
func (t *ToolSpec[I]) Domain() string             { return t.domain }
func (t *ToolSpec[I]) Strict() bool               { return t.strict }
func (t *ToolSpec[I]) Categories() []string       { return t.categories }
func (t *ToolSpec[I]) Keywords() []string         { return t.keywords }
func (t *ToolSpec[I]) SyntheticQueries() []string { return t.queries }

func (t *ToolSpec[I]) ParameterSchema() map[string]any { return t.parameters.Raw() }
func (t *ToolSpec[I]) OutputSchema() map[string]any    { return t.output }

func (t *ToolSpec[I]) UnrecoverableErrorInstructions() string { return t.errorInstructions }

// Bind connects a required handler to the checked specification. It does not change the
// definition, so each worker can supply a handler with its own configuration.
func (t *ToolSpec[I]) Bind(call func(
	context.Context, LoopData, I,
) (*ToolExecutionResponse, error)) Tool[I] {
	if call == nil {
		panic(fmt.Errorf("tool %q: call handler is required", t.name))
	}
	return &definedTool[I]{ToolSpec: t, call: call}
}

type definedTool[I any] struct {
	*ToolSpec[I]
	call func(context.Context, LoopData, I) (*ToolExecutionResponse, error)
}

// CompileToolSchema reuses the validator only for Gent's own bound tools. A custom tool can
// wrap a built tool and replace ParameterSchema. Its declared schema must still be checked.
func CompileToolSchema(tool any, raw map[string]any) (*schema.Schema, error) {
	if bound, ok := tool.(interface{ compiledParameters() *schema.Schema }); ok {
		return bound.compiledParameters(), nil
	}
	return schema.Compile(raw)
}

func (t *definedTool[I]) compiledParameters() *schema.Schema {
	return t.parameters
}

func (t *definedTool[I]) Call(ctx context.Context, data LoopData, input I) (
	*ToolExecutionResponse, error,
) {
	return t.call(ctx, data, input)
}

func (t *definedTool[I]) Recover(ctx context.Context, request *ToolRecoveryRequest[I]) (
	*ToolRecoveryResponse, error,
) {
	if t.recover == nil {
		return nil, fmt.Errorf("tool %q has no recovery handler", t.name)
	}
	return t.recover(ctx, request)
}

// OutputSchemaFrom infers domain-data guidance from the Go type, not example field values.
// Typed nil pointers provide a type. Untyped nil is an inference error reported by Build.
// Custom encodings can require an explicit OutputSchema. Runtime results are not validated.
func (b *definitionBuilder[I, R]) OutputSchemaFrom(example any) *definitionBuilder[I, R] {
	b.tool.output, b.outputType, b.outputError = nil, reflect.TypeOf(example), nil
	if b.outputType == nil {
		b.outputError = fmt.Errorf("tool %q: output example has no type", b.tool.name)
	}
	return b
}

// UnrecoverableErrorInstructions sets authored model guidance for an unexpected Call error.
// Empty text selects execution guidance, then the built-in default. Raw errors remain private.
func (b *definitionBuilder[I, R]) UnrecoverableErrorInstructions(
	value string,
) *definitionBuilder[I, R] {
	b.tool.errorInstructions = value
	return b
}
