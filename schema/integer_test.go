package schema

import (
	"encoding/json"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestOutputIntegerRanges(t *testing.T) {
	type score int8
	type input struct{ typ reflect.Type }
	type expected struct{ low, high json.Number }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	signed := expected{"-9223372036854775808", "9223372036854775807"}
	unsigned := expected{"0", "18446744073709551615"}
	cases := []testCase{
		{"int", input{reflect.TypeFor[int]()}, signed},
		{"int8", input{reflect.TypeFor[int8]()}, expected{"-128", "127"}},
		{"int16", input{reflect.TypeFor[int16]()}, expected{"-32768", "32767"}},
		{"int32", input{reflect.TypeFor[int32]()}, expected{"-2147483648", "2147483647"}},
		{"int64", input{reflect.TypeFor[int64]()}, signed},
		{"uint", input{reflect.TypeFor[uint]()}, unsigned},
		{"uint8", input{reflect.TypeFor[uint8]()}, expected{"0", "255"}},
		{"uint16", input{reflect.TypeFor[uint16]()}, expected{"0", "65535"}},
		{"uint32", input{reflect.TypeFor[uint32]()}, expected{"0", "4294967295"}},
		{"uint64", input{reflect.TypeFor[uint64]()}, unsigned},
		{"uintptr", input{reflect.TypeFor[uintptr]()}, unsigned},
		{"named", input{reflect.TypeFor[score]()}, expected{"-128", "127"}},
		{"duration in nanoseconds", input{reflect.TypeFor[time.Duration]()}, signed},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			raw, err := FromOutputType(test.input.typ)
			if !assert.NoError(t, err) {
				return
			}
			want := map[string]any{"type": "integer",
				"minimum": test.expected.low, "maximum": test.expected.high}
			assert.Equal(t, want, raw)
			compiled, err := Compile(raw)
			if !assert.NoError(t, err) {
				return
			}
			assert.Equal(t, want, compiled.Raw())
			assert.NoError(t, compiled.Validate(test.expected.low))
			assert.NoError(t, compiled.Validate(test.expected.high))
		})
	}
}

func TestOutputIntegerFieldConstraints(t *testing.T) {
	type result struct {
		Score *int8  `json:"score"`
		ID    uint64 `json:"id"`
	}
	type input struct{ field *FieldBuilder }
	type expected struct {
		low, high json.Number
		err       string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	cases := []testCase{
		{"narrow", input{Field("score").Min(-10).Max(99)}, expected{low: "-10", high: "99"}},
		{"one value", input{Field("score").Min(127)}, expected{low: "127", high: "127"}},
		{"wide", input{Field("score").Min(-999).Max(999)}, expected{low: "-128", high: "127"}},
		{"fractional", input{Field("score").Min(-1.5).Max(2.7)}, expected{low: "-1", high: "2"}},
		{"no integer", input{Field("score").Min(0.1).Max(0.9)},
			expected{err: `field "score": minimum exceeds maximum`}},
		{"out of range", input{Field("score").Min(128)},
			expected{err: `field "score": minimum exceeds maximum`}},
		{"enum overflow", input{Field("score").Enum(127, 128)},
			expected{err: `field "score": enum value 128 does not match the field schema`}},
		{"unsigned", input{Field("id").Min(-1).Max(1 << 64)},
			expected{low: "0", high: "18446744073709551615"}},
		{"one above unsigned maximum", input{Field("id").Min(1 << 64)},
			expected{err: `field "id": minimum exceeds maximum`}},
		{"nonfinite", input{Field("id").Max(math.Inf(1))},
			expected{err: `field "id": maximum must be finite`}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			raw, err := FromOutputType(reflect.TypeFor[result]())
			if !assert.NoError(t, err) {
				return
			}
			err = ApplyFields(raw, []*FieldBuilder{test.input.field})
			if test.expected.err != "" {
				assert.EqualError(t, err, test.expected.err)
				return
			}
			assert.NoError(t, err)
			fields := raw["properties"].(map[string]any)
			actual := nonNull(fields[test.input.field.path].(map[string]any))
			assert.Equal(t, map[string]any{"type": "integer",
				"minimum": test.expected.low, "maximum": test.expected.high}, actual)
		})
	}
}
