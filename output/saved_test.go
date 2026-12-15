package output_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
)

func savedValue(t *testing.T, codecs *gent.CodecRegistry, value any) *gent.SavedOutcome {
	t.Helper()
	encoded, err := codecs.Encode(value)
	if !assert.NoError(t, err) {
		t.FailNow()
	}
	return &gent.SavedOutcome{
		Value: &encoded, CompletedAt: time.Unix(1700000000, 0).UTC(),
		Result: &gent.ExecutionResult{TurnId: "turn", Status: gent.ExecutionFinished,
			TerminationReason: gent.TerminationSuccess},
	}
}

func readJSON[T any](codecs *gent.CodecRegistry, outcome *gent.SavedOutcome) (any, error) {
	return output.DecodeSavedJSON[T](codecs, outcome)
}

func TestSavedNilInterface(t *testing.T) {
	codecs := gent.NewCodecRegistry()
	outcome := savedValue(t, codecs, nil)
	got, err := gent.SavedOutputValue[any](codecs, outcome)
	assert.NoError(t, err)
	assert.Nil(t, got)
	absent, err := gent.SavedOutputValue[any](codecs, nil)
	assert.EqualError(t, err, "gent: saved outcome has no accepted typed value")
	assert.Nil(t, absent)
	var missing *gent.Outcome
	reply, err := missing.Text()
	assert.Equal(t, "", reply)
	assert.EqualError(t, err, "gent: saved outcome has no accepted typed value")
	answer, err := output.DecodeAnswer[any](missing)
	assert.Nil(t, answer)
	assert.EqualError(t, err, "gent: saved outcome has no accepted typed value")
}

func TestDecodeAnswer(t *testing.T) {
	type decision struct {
		ID    any  `json:"id"`
		Score int8 `json:"score"`
	}
	type input struct{ value any }
	type expected struct {
		answer *decision
		err    string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	const prefix = "output: decode saved JSON as *output_test.decision: "
	for _, test := range []testCase{
		{"exact", input{json.RawMessage(`{"id":9007199254740993,"score":127}`)},
			expected{answer: &decision{ID: json.Number("9007199254740993"), Score: 127}}},
		{"JSON null", input{json.RawMessage(`null`)}, expected{}},
		{"extra field", input{json.RawMessage(`{"extra":2}`)},
			expected{err: prefix + `json: unknown field "extra"`}},
		{"overflow", input{json.RawMessage(`{"score":128}`)},
			expected{err: prefix +
				"json: cannot unmarshal number 128 into Go struct field decision.score of type int8"}},
		{"text", input{`{"score":123}`},
			expected{err: "gent: saved output has type string, expected *output_test.decision"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			writer := gent.NewCodecRegistry()
			document, err := writer.Marshal(savedValue(t, writer, test.input.value))
			if !assert.NoError(t, err) {
				return
			}
			outcome, err := gent.NewCodecRegistry().OpenOutcome(document)
			if !assert.NoError(t, err) {
				return
			}
			answer, err := output.DecodeAnswer[*decision](outcome)
			assert.Equal(t, test.expected.answer, answer)
			if test.expected.err == "" {
				assert.NoError(t, err)
			} else {
				assert.EqualError(t, err, test.expected.err)
			}
		})
	}
}

func TestDecodeSavedJSON(t *testing.T) {
	type input struct {
		value any
		read  func(*gent.CodecRegistry, *gent.SavedOutcome) (any, error)
	}
	type expected struct {
		value any
		err   string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	const wrongType = "gent: saved output has type string, expected json.RawMessage"
	const asOrder = "output: decode saved JSON as output_test.order: "
	const number = "0.123456789012345678901"
	for _, test := range []testCase{
		{"exact numbers", input{json.RawMessage(`{"id":9007199254740993,"cost":` + number + `}`),
			readJSON[any]}, expected{value: map[string]any{
			"id": json.Number("9007199254740993"), "cost": json.Number(number),
		}}},
		{"null pointer", input{json.RawMessage(`null`), readJSON[*order]},
			expected{value: (*order)(nil)}},
		{"null interface", input{json.RawMessage(`null`), readJSON[any]}, expected{}},
		{"null document", input{json.RawMessage(`null`), readJSON[json.RawMessage]},
			expected{value: json.RawMessage(`null`)}},
		{"null scalar", input{json.RawMessage(`null`), readJSON[int]},
			expected{0, "output: decode saved JSON as int: null cannot be stored as int"}},
		{"null field", input{json.RawMessage(`{"id":5,"quantity":null}`), readJSON[order]},
			expected{order{}, asOrder + `field "quantity": null cannot be stored as int8`}},
		{"unknown field", input{json.RawMessage(`{"id":5,"extra":1}`), readJSON[order]},
			expected{order{}, asOrder + `json: unknown field "extra"`}},
		{"overflow after first field", input{json.RawMessage(`{"id":5,"quantity":128}`),
			readJSON[order]}, expected{order{}, asOrder +
			"json: cannot unmarshal number 128 into Go struct field order.quantity of type int8"}},
		{"fixed array", input{json.RawMessage(`[1,2,3]`), readJSON[[2]int]},
			expected{[2]int{}, "output: decode saved JSON as [2]int: " +
				"array has 3 elements; [2]int requires 2"}},
		{"unsupported type", input{json.RawMessage(`null`), readJSON[error]},
			expected{nil, "output: decode saved JSON: unsupported JSON result type error"}},
		{"text that looks like JSON", input{`{"id":5}`, readJSON[order]},
			expected{order{}, wrongType}},
		{"nil buffer", input{json.RawMessage(nil), readJSON[any]},
			expected{nil, "output: decode saved JSON: EOF"}},
		{"invalid UTF-8", input{json.RawMessage{'"', 0xff, '"'}, readJSON[string]},
			expected{"", "output: saved JSON must be valid UTF-8"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			codecs := gent.NewCodecRegistry()
			outcome := savedValue(t, codecs, test.input.value)
			got, err := test.input.read(codecs, outcome)
			assert.Equal(t, test.expected.value, got)
			if test.expected.err != "" {
				assert.EqualError(t, err, test.expected.err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestDecodeSavedPresence(t *testing.T) {
	codecs := gent.NewCodecRegistry()
	out, err := output.NewSchemaOutput[*int](map[string]any{"type": []string{"integer", "null"}})
	if !assert.NoError(t, err) {
		return
	}
	type input struct{ outcome *gent.SavedOutcome }
	type expected struct {
		value *int
		err   string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	const absent = "gent: saved outcome has no accepted typed value"
	zero := 0
	paused := &gent.SavedOutcome{Result: &gent.ExecutionResult{
		Status: gent.ExecutionPaused, TerminationReason: gent.TerminationStopped,
	}}
	for _, test := range []testCase{
		{"no outcome", input{}, expected{err: absent}},
		{"no answer", input{paused}, expected{err: absent}},
		{"typed nil pointer", input{savedValue(t, codecs, (*int)(nil))}, expected{}},
		{"JSON null", input{savedValue(t, codecs, json.RawMessage(`null`))}, expected{}},
		{"JSON zero", input{savedValue(t, codecs, json.RawMessage(`0`))}, expected{value: &zero}},
		{"wrong typed value", input{savedValue(t, codecs, "0")},
			expected{err: "gent: saved output has type string, expected *int"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := out.DecodeSaved(codecs, test.input.outcome)
			assert.Equal(t, test.expected.value, got)
			if test.expected.err != "" {
				assert.EqualError(t, err, test.expected.err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestDecodeSavedDoesNotApplyNewConstraints(t *testing.T) {
	codecs := gent.NewCodecRegistry()
	earlier := savedValue(t, codecs, json.RawMessage(`{"quantity":1}`))
	current, err := output.NewSchemaOutput[order](map[string]any{
		"type": "object", "properties": map[string]any{
			"quantity": map[string]any{"type": "integer", "minimum": 10},
		},
	})
	if !assert.NoError(t, err) {
		return
	}
	got, err := current.DecodeSaved(codecs, earlier)
	assert.NoError(t, err)
	assert.Equal(t, order{Quantity: 1}, got)
}

type savedCode string
type savedCodeCodec struct{ err error }

func (savedCodeCodec) Type() string                              { return "test.savedCode" }
func (savedCodeCodec) Version() int                              { return 1 }
func (savedCodeCodec) Encode(value any) (json.RawMessage, error) { return json.Marshal(value) }
func (codec savedCodeCodec) Decode(data json.RawMessage) (any, error) {
	if codec.err != nil {
		return nil, codec.err
	}
	var value savedCode
	err := json.Unmarshal(data, &value)
	return value, err
}

func TestDecodeSavedCodecFailure(t *testing.T) {
	writer := gent.NewCodecRegistry()
	assert.NoError(t, writer.Register(savedCode(""), savedCodeCodec{}))
	outcome := savedValue(t, writer, savedCode("ABC"))
	decoded, err := gent.SavedOutputValue[savedCode](writer, outcome)
	assert.NoError(t, err)
	assert.Equal(t, savedCode("ABC"), decoded)

	reader := gent.NewCodecRegistry()
	missing, err := gent.SavedOutputValue[savedCode](reader, outcome)
	assert.Equal(t, savedCode(""), missing)
	assert.EqualError(t, err, `gent: decode saved output: gent: unknown codec "test.savedCode"`)
	cause := errors.New("dictionary unavailable")
	assert.NoError(t, reader.Register(savedCode(""), savedCodeCodec{err: cause}))
	failed, err := output.DecodeSavedJSON[order](reader, outcome)
	assert.Equal(t, order{}, failed)
	assert.ErrorIs(t, err, cause)
	assert.EqualError(t, err, `gent: decode saved output: gent: decode codec "test.savedCode": `+
		"dictionary unavailable")

	// A service can show the accepted result even if its answer decoder is unavailable.
	document, err := writer.Marshal(outcome)
	if !assert.NoError(t, err) {
		return
	}
	unregistered, err := gent.NewCodecRegistry().OpenOutcome(document)
	if !assert.NoError(t, err) {
		return
	}
	missing, err = output.DecodeAnswer[savedCode](unregistered)
	assert.Equal(t, savedCode(""), missing)
	assert.EqualError(t, err, `gent: decode saved output: gent: unknown codec "test.savedCode"`)
	opened, err := reader.OpenOutcome(document)
	if !assert.NoError(t, err) {
		return
	}
	assert.Equal(t, outcome.Result, opened.Result)
	code, err := output.DecodeAnswer[savedCode](opened)
	assert.Equal(t, savedCode(""), code)
	assert.ErrorIs(t, err, cause)
	assert.EqualError(t, err, `gent: decode saved output: gent: decode codec "test.savedCode": `+
		"dictionary unavailable")
	recovered, err := writer.OpenOutcome(document)
	if !assert.NoError(t, err) {
		return
	}
	code, err = output.DecodeAnswer[savedCode](recovered)
	assert.NoError(t, err)
	assert.Equal(t, savedCode("ABC"), code)
}
