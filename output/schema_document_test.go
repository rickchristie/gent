package output_test

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/output"
	"github.com/rickchristie/gent/schema"
	"github.com/stretchr/testify/assert"
)

func TestInferredSchemaDocument(t *testing.T) {
	caller, err := output.NewJsonOutput[order](schema.Field("quantity").Min(1))
	if !assert.NoError(t, err) {
		return
	}
	caller.SetCustomValidator("manual review", func(
		_ *gent.ExecutionContext, value order,
	) (*gent.OutputValidationResult, error) {
		return &gent.OutputValidationResult{Steering: text("Request approval.")}, nil
	})
	want := map[string]any{
		"type": "object", "additionalProperties": false,
		"required": []any{"id", "quantity"},
		"properties": map[string]any{
			"id": map[string]any{"type": "integer", "minimum": json.Number("0"),
				"maximum": json.Number("18446744073709551615")},
			"quantity": map[string]any{"type": "integer", "minimum": json.Number("1"),
				"maximum": json.Number("127")},
			"note": map[string]any{"type": "string"},
		},
	}
	encoded, err := json.Marshal(want)
	assert.NoError(t, err)
	var contract output.PortableSchema = caller
	document, err := contract.MarshalSchema()
	assert.NoError(t, err)
	if !assert.Equal(t, json.RawMessage(encoded), document) {
		return
	}
	worker, err := output.NewSchemaOutputFromJSON[json.RawMessage](document)
	if !assert.NoError(t, err) {
		return
	}
	// A database driver may reuse its buffer. A request hook may edit the request schema.
	clear(document)
	request := gent.NewModelCallRequest(nil)
	assert.NoError(t, worker.Configure(request))
	clear(request.Options.ResponseSchema)
	next := gent.NewModelCallRequest(nil)
	assert.NoError(t, worker.Configure(next))
	expectedRequest := gent.NewModelCallRequest(nil)
	expectedRequest.Options.ResponseSchema = want
	expectedRequest.Options.ResponseMIMEType = "application/json"
	expectedRequest.Options.ResponseModalities = []string{"text"}
	assert.Equal(t, expectedRequest, next)
	assert.Equal(t, caller.Instructions(), worker.Instructions())
	original, err := contract.MarshalSchema()
	assert.NoError(t, err)
	assert.Equal(t, json.RawMessage(encoded), original)
	saved, err := worker.MarshalSchema()
	assert.NoError(t, err)
	assert.Equal(t, original, saved)

	// Only the caller has the application rule. A typed worker still gets Go decoding.
	typed, err := output.NewSchemaOutputFromJSON[order](saved)
	if !assert.NoError(t, err) {
		return
	}
	const answer = `{"id":18446744073709551615,"quantity":1}`
	checked, err := caller.Process(execution(t), text(answer))
	assert.NoError(t, err)
	assert.Equal(t, &gent.OutputResult[order]{Steering: text("Request approval.")}, checked)
	got, err := typed.Process(execution(t), text(answer))
	assert.NoError(t, err)
	assert.Equal(t, &gent.OutputResult[order]{Accepted: true, Content: text(answer),
		Value: order{ID: 18446744073709551615, Quantity: 1}}, got)
	raw, err := worker.Process(execution(t), text(answer))
	assert.NoError(t, err)
	assert.Equal(t, &gent.OutputResult[json.RawMessage]{Accepted: true, Content: text(answer),
		Value: json.RawMessage(answer)}, raw)

	type input struct{ answer string }
	type expected struct{ path, detail string }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	cases := []testCase{
		{"inferred bound", input{`{"id":18446744073709551616,"quantity":1}`},
			expected{"/id", "maximum: got 18446744073709551616, want 18446744073709551615"}},
		{"caller constraint", input{`{"id":1,"quantity":0}`},
			expected{"/quantity", "minimum: got 0, want 1"}},
	}
	directory, err := os.Getwd()
	assert.NoError(t, err)
	location := "file://" + filepath.ToSlash(filepath.Join(directory, "schema.json")) + "#"
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			result, err := worker.Process(execution(t), text(test.input.answer))
			assert.NoError(t, err)
			message := fmt.Sprintf(`%s: jsonschema validation failed with '%s'
- at '%s': %s. Return corrected JSON.`,
				"The JSON does not match the schema: schema validation failed", location,
				test.expected.path, test.expected.detail)
			assert.Equal(t, &gent.OutputResult[json.RawMessage]{Steering: text(message)}, result)
		})
	}
}

func TestExplicitSchemaDocument(t *testing.T) {
	const exact = "0.123456789012345678901"
	raw := map[string]any{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"$ref":    "#/$defs/price",
		"$defs": map[string]any{"price": map[string]any{
			"type": "number", "enum": []any{json.Number(exact)},
		}},
	}
	caller, err := output.NewSchemaOutput[json.Number](raw)
	if !assert.NoError(t, err) {
		return
	}
	want, err := json.Marshal(raw)
	assert.NoError(t, err)
	clear(raw)
	var contract output.PortableSchema = caller
	document, err := contract.MarshalSchema()
	assert.NoError(t, err)
	assert.Equal(t, json.RawMessage(want), document)
	worker, err := output.NewSchemaOutputFromJSON[json.Number](document)
	if !assert.NoError(t, err) {
		return
	}
	again, err := worker.MarshalSchema()
	assert.NoError(t, err)
	assert.Equal(t, document, again)
	assert.Equal(t, caller.Instructions(), worker.Instructions())
	accepted, err := worker.Process(execution(t), text(exact))
	assert.NoError(t, err)
	assert.Equal(t, &gent.OutputResult[json.Number]{Accepted: true, Value: json.Number(exact),
		Content: text(exact)}, accepted)
	const different = "0.123456789012345678902"
	rejected, err := caller.Process(execution(t), text(different))
	assert.NoError(t, err)
	assert.False(t, rejected.Accepted)
	result, err := worker.Process(execution(t), text(different))
	assert.NoError(t, err)
	assert.Equal(t, rejected, result)
}

func TestSchemaDocumentErrors(t *testing.T) {
	_, invalid := output.NewSchemaOutput[int](map[string]any{"minimum": "4"})
	if !assert.Error(t, invalid) {
		return
	}
	type input struct{ document json.RawMessage }
	type expected struct{ err string }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	const compile = "output: compile JSON schema: "
	const parse = compile + "failed to parse schema: "
	const object = compile + "schema must be a JSON object"
	cases := []testCase{
		{"missing", input{nil}, expected{parse + "EOF"}},
		{"incomplete", input{json.RawMessage(`{`)}, expected{parse + "unexpected EOF"}},
		{"trailing data", input{json.RawMessage(`{} {}`)},
			expected{parse + "invalid character after top-level value"}},
		{"null", input{json.RawMessage(`null`)}, expected{object}},
		{"boolean", input{json.RawMessage(`true`)}, expected{object}},
		{"array", input{json.RawMessage(`[]`)}, expected{object}},
		{"invalid UTF-8", input{json.RawMessage("{\"title\":\"\xff\"}")},
			expected{compile + "schema must be valid UTF-8"}},
		{"invalid constraint", input{json.RawMessage(`{"minimum":"4"}`)}, expected{invalid.Error()}},
		{"wrong destination", input{json.RawMessage(`{"type":"string"}`)},
			expected{"output: JSON schema type string cannot be stored as int"}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			out, err := output.NewSchemaOutputFromJSON[int](test.input.document)
			assert.Nil(t, out)
			assert.EqualError(t, err, test.expected.err)
		})
	}
}

func TestPortableSchemaRequiresProcessor(t *testing.T) {
	// A typed nil pointer in an optional schema field makes the interface non-nil.
	type input struct{ contract output.PortableSchema }
	type expected struct {
		document json.RawMessage
		err      string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	missing := expected{nil, "output: JSON schema is required"}
	cases := []testCase{
		{"nil inferred", input{(*output.JsonOutput[order])(nil)}, missing},
		{"nil explicit", input{(*output.SchemaOutput[int])(nil)}, missing},
		{"empty inferred", input{&output.JsonOutput[order]{}}, missing},
		{"empty explicit", input{&output.SchemaOutput[int]{}}, missing},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			document, err := test.input.contract.MarshalSchema()
			assert.Equal(t, test.expected.document, document)
			assert.EqualError(t, err, test.expected.err)
		})
	}
}

func TestSchemaDocumentCannotLoadWorkerFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "local.json")
	if !assert.NoError(t, os.WriteFile(path, []byte(`{"type":"integer"}`), 0600)) {
		return
	}
	ref := (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String()
	raw := map[string]any{"$ref": ref}
	// Existing local schemas still work, but must fail before a job saves an incomplete schema.
	local, err := output.NewSchemaOutput[int](raw)
	if !assert.NoError(t, err) {
		return
	}
	var contract output.PortableSchema = local
	saved, err := contract.MarshalSchema()
	assert.Nil(t, saved)
	assert.EqualError(t, err, fmt.Sprintf(
		"output: marshal JSON schema: schema needs external resource %q", ref))
	document, err := json.Marshal(raw)
	assert.NoError(t, err)
	out, err := output.NewSchemaOutputFromJSON[int](document)
	assert.Nil(t, out)
	assert.EqualError(t, err, fmt.Sprintf("output: compile JSON schema: "+
		"failed to compile schema: failing loading %q: "+
		"external resources are disabled for saved schemas", ref))
}
