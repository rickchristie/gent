package output

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/schema"
)

// PortableSchema lets a service accept a [JsonOutput] or [SchemaOutput] without knowing its Go
// result type. The service can save the caller's schema without compiling it again.
// Use [NewSchemaOutputFromJSON] to check raw JSON from storage or an external caller.
type PortableSchema interface {
	// MarshalSchema returns an owned JSON Schema document. It excludes custom validators
	// and fails if the processor is uninitialized or the schema needs an external file.
	MarshalSchema() (json.RawMessage, error)
	portableSchema()
}

// JsonOutput infers its schema once from T. Root pointers select the Go return type; they do not
// make the JSON root nullable. JSON field names and omission tags determine field presence.
// Integer bounds match the Go type. Field constraints can narrow that range.
type JsonOutput[T any] struct{ jsonOutput[T] }

// SchemaOutput uses the same explicit schema builders as tool parameters. T remains the direct
// result type. The schema is compiled and copied before the output is shared between executions.
type SchemaOutput[T any] struct{ jsonOutput[T] }

type jsonOutput[T any] struct {
	schema    *schema.Schema
	document  string
	validator customValidator[T]
}

func (*jsonOutput[T]) portableSchema() {}

var errSchemaRequired = errors.New("output: JSON schema is required")

func NewJsonOutput[T any](fields ...*schema.FieldBuilder) (*JsonOutput[T], error) {
	typ := reflect.TypeFor[T]()
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	raw, err := schema.FromOutputType(typ)
	if err != nil {
		return nil, fmt.Errorf("output: infer JSON schema: %w", err)
	}
	if err := schema.ApplyFields(raw, fields); err != nil {
		return nil, fmt.Errorf("output: configure JSON schema: %w", err)
	}
	processor, err := NewSchemaOutput[T](raw)
	if err != nil {
		return nil, err
	}
	return &JsonOutput[T]{jsonOutput: processor.jsonOutput}, nil
}

func NewSchemaOutput[T any](raw map[string]any) (*SchemaOutput[T], error) {
	return newSchemaOutput[T](schema.Compile(raw))
}

// NewSchemaOutputFromJSON compiles one self-contained JSON Schema object and checks that T
// can receive its results. Use json.RawMessage for T to receive the validated JSON on a worker
// that does not know the caller's Go type. Register any custom validator on the worker.
func NewSchemaOutputFromJSON[T any](document json.RawMessage) (*SchemaOutput[T], error) {
	return newSchemaOutput[T](schema.CompileJSON(document))
}

func newSchemaOutput[T any](compiled *schema.Schema, err error) (*SchemaOutput[T], error) {
	if err != nil {
		return nil, fmt.Errorf("output: compile JSON schema: %w", err)
	}
	if compiled == nil {
		return nil, errSchemaRequired
	}
	if err := compiled.CheckOutputType(reflect.TypeFor[T]()); err != nil {
		return nil, fmt.Errorf("output: %w", err)
	}
	encoded, err := json.Marshal(compiled.Raw())
	if err != nil {
		return nil, fmt.Errorf("output: describe JSON schema: %w", err)
	}
	return &SchemaOutput[T]{jsonOutput[T]{schema: compiled, document: string(encoded)}}, nil
}

// MarshalSchema returns an owned JSON Schema object with the inferred fields and constraints.
// It excludes the Go type and custom validator. Load it with NewSchemaOutputFromJSON.
func (o *JsonOutput[T]) MarshalSchema() (json.RawMessage, error) {
	if o == nil {
		return nil, errSchemaRequired
	}
	return o.marshalSchema()
}

// MarshalSchema returns an owned copy of the explicit JSON Schema without the custom validator.
// It returns an error if compilation required a file outside the document.
func (o *SchemaOutput[T]) MarshalSchema() (json.RawMessage, error) {
	if o == nil {
		return nil, errSchemaRequired
	}
	return o.marshalSchema()
}

func (o *jsonOutput[T]) marshalSchema() (json.RawMessage, error) {
	if o.schema == nil {
		return nil, errSchemaRequired
	}
	if err := o.schema.CheckSelfContained(); err != nil {
		return nil, fmt.Errorf("output: marshal JSON schema: %w", err)
	}
	return json.RawMessage(o.document), nil
}

func (o *JsonOutput[T]) SetCustomValidator(
	name string, callback gent.OutputCustomValidator[T],
) *JsonOutput[T] {
	o.validator = customValidator[T]{name: name, call: callback}
	return o
}

func (o *SchemaOutput[T]) SetCustomValidator(
	name string, callback gent.OutputCustomValidator[T],
) *SchemaOutput[T] {
	o.validator = customValidator[T]{name: name, call: callback}
	return o
}

func (o *jsonOutput[T]) Instructions() string {
	// Some endpoints cannot combine native JSON controls and tools. The caller can include
	// these instructions for that path; code fences still fail local validation.
	return "Return one JSON value. Do not use Markdown code fences or other text. " +
		"Match this schema: " + o.document
}

func (o *jsonOutput[T]) Configure(request *gent.ModelCallRequest) error {
	if err := o.validator.check(); err != nil {
		return err
	}
	// Configure supplies an editable request. Its schema must be independent of the compiled
	// contract shared by other calls, including callers that use an adapter directly.
	var owned map[string]any
	if err := decodeJSON(strings.NewReader(o.document), &owned); err != nil {
		return err
	}
	request.Options.ResponseSchema = owned
	request.Options.ResponseMIMEType = "application/json"
	request.Options.ResponseModalities = []string{"text"}
	return nil
}

func (o *jsonOutput[T]) Process(
	execCtx *gent.ExecutionContext, content []gent.ContentPart,
) (processed *gent.OutputResult[T], processErr error) {
	local := true
	defer func() {
		if local {
			publishLocalResult(execCtx, "json", processed, processErr)
		}
	}()
	if err := o.validator.check(); err != nil {
		return nil, err
	}
	if err := execCtx.Context().Err(); err != nil {
		return nil, err
	}
	text, _, ok := textContent(content)
	if !ok {
		return reject[T]("The answer must contain JSON text only. Return one JSON value."), nil
	}
	var document any
	if err := decodeJSON(strings.NewReader(text), &document); err != nil {
		return reject[T](fmt.Sprintf("Invalid JSON: %v. "+
			"Return one complete JSON value without Markdown code fences or other text.", err)), nil
	}
	if err := o.schema.Validate(document); err != nil {
		return reject[T](fmt.Sprintf("The JSON does not match the schema: %v. Return corrected JSON.",
			err)), nil
	}
	value, err := decodeJSONValue[T](strings.NewReader(text), document)
	if err != nil {
		return reject[T](fmt.Sprintf("The JSON cannot be stored as %s: %v. Return corrected JSON.",
			reflect.TypeFor[T](), err)), nil
	}
	// Delivery is derived from T, so custom JSON mappings cannot leave the displayed answer
	// different from the value returned to the caller. Validate that representation as well.
	delivery, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("output: encode JSON result: %w", err)
	}
	var delivered any
	if err := decodeJSON(bytes.NewReader(delivery), &delivered); err != nil {
		return nil, err
	}
	if err := o.schema.Validate(delivered); err != nil {
		return reject[T](fmt.Sprintf(
			"The stored JSON value does not match the schema: %v. Return corrected JSON.", err)), nil
	}
	local = false
	execCtx.PublishOutputValidation(gent.OutputValidationLocal, "json", true, nil, nil)
	if result, err := o.validator.validate(execCtx, value); result != nil || err != nil {
		return result, err
	}
	return &gent.OutputResult[T]{Accepted: true, Value: value,
		Content: []gent.ContentPart{gent.TextContent{Text: string(delivery)}}}, nil
}

// The exact-number tree catches null scalars and fixed array length changes that Go silently
// accepts. Go decoding applies field mappings, custom JSON methods and numeric range checks.
func decodeJSONValue[T any](input io.Reader, document any) (T, error) {
	var zero, value T
	if err := schema.CheckOutputShape(document, reflect.TypeFor[T]()); err != nil {
		return zero, err
	}
	if err := decodeJSON(input, &value); err != nil {
		return zero, err
	}
	return value, nil
}

func decodeJSON(input io.Reader, target any) error {
	decoder := json.NewDecoder(input)
	decoder.UseNumber()
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err != nil {
			return err
		}
		return errors.New("more than one JSON value")
	}
	return nil
}
