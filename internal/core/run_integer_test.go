package gent

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReplayRejectsInvalidEventRange(t *testing.T) {
	type input struct{ previous int }
	type expected struct{ detail string }
	type testCase struct {
		name string
		in   input
		want expected
	}
	codecs := NewCodecRegistry()
	runId, rows := recordedStateFixture(t, 1, codecs, nil)
	for _, test := range []testCase{
		{"negative", input{-1}, expected{"gent: negative previous event sequence number"}},
		{"exhausted", input{math.MaxInt},
			expected{"gent: batch event sequence is empty or overflows int"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var batch SaveBatch
			require.NoError(t, codecs.Unmarshal(rows[0], &batch))
			batch.PreviousEventSequenceNumber = test.in.previous
			for _, archive := range []bool{false, true} {
				target := newStoredBatchTarget(t, archive, runId, codecs)
				before := target.capture()
				result, err := target.decoded(&batch, codecs)
				require.NoError(t, err)
				assert.Equal(t, &ApplyStateResult{Status: ApplyInvalid,
					Reason: ApplyReasonInvalidData, Detail: test.want.detail}, result)
				assert.Equal(t, before, target.capture())
			}
		})
	}
}

func TestStoredCallPositionFitsNativeInt(t *testing.T) {
	type input struct{ number string }
	type expected struct {
		value ContextRuntime
		err   string
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	codecs := NewCodecRegistry()
	beyond := uint64(math.MaxInt) + 1
	for _, test := range []testCase{
		{"negative ID", input{"-1"},
			expected{err: "gent.ContextRuntime.NextToolCall: gent: negative position -1"}},
		{"last ID", input{fmt.Sprint(math.MaxInt)},
			expected{ContextRuntime{NextToolCall: math.MaxInt}, ""}},
		{"overflow", input{fmt.Sprint(beyond)}, expected{err: fmt.Sprintf(
			"%sContextRuntime.NextToolCall: json: cannot unmarshal number %d into Go value of type int",
			gentWirePrefix, beyond)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			component, err := codecs.Encode(ContextRuntime{})
			require.NoError(t, err)
			var fields map[string]EncodedValue
			require.NoError(t, json.Unmarshal(component.Data, &fields))
			call := fields["NextToolCall"]
			assert.Equal(t, "/int", call.Type)
			assert.Equal(t, "/int", call.DeclaredType)
			call.Data = json.RawMessage(test.in.number)
			fields["NextToolCall"] = call
			component.Data, err = json.Marshal(fields)
			require.NoError(t, err)
			value, err := codecs.Decode(component)
			if test.want.err != "" {
				assert.EqualError(t, err, test.want.err)
				assert.Nil(t, value)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, test.want.value, value)
		})
	}
}

func TestRuntimeCountersUseNativeInt(t *testing.T) {
	type input struct {
		counts map[string]int
		custom bool
	}
	type expected struct {
		counts map[string]int
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	const large = 1<<53 + 1
	tests := []testCase{
		{"nil", input{}, expected{}},
		{"empty", input{counts: map[string]int{}}, expected{map[string]int{}}},
		{"large", input{counts: map[string]int{"used": large}},
			expected{map[string]int{"used": large}}},
		{"registered counter map", input{map[string]int{"used": large}, true},
			expected{map[string]int{"used": large}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			codecs := NewCodecRegistry()
			if test.in.custom {
				codec := concreteErrorCodec[map[string]int]{"test/counters"}
				require.NoError(t, codecs.Register(map[string]int{}, codec))
			}
			value := ContextRuntime{Counters: test.in.counts, TurnCounterBaselines: test.in.counts}
			component, err := codecs.Encode(value)
			require.NoError(t, err)
			var fields map[string]EncodedValue
			require.NoError(t, json.Unmarshal(component.Data, &fields))
			want, err := codecs.Encode(test.want.counts)
			require.NoError(t, err)
			want.DeclaredType = "map[/string]/int"
			assert.Equal(t, want, fields["Counters"])
			assert.Equal(t, want, fields["TurnCounterBaselines"])

			data, err := codecs.Marshal(value)
			require.NoError(t, err)
			var loaded ContextRuntime
			require.NoError(t, codecs.Unmarshal(data, &loaded))
			assert.Equal(t, value, loaded)
			copy, err := codecs.Clone(value)
			require.NoError(t, err)
			assert.Equal(t, value, copy)
			if test.in.counts != nil {
				before := maps.Clone(test.in.counts)
				loaded.Counters["new"] = 1
				copy.(ContextRuntime).Counters["new"] = 2
				assert.Equal(t, before, loaded.TurnCounterBaselines)
				assert.Equal(t, before, copy.(ContextRuntime).TurnCounterBaselines)
				assert.Equal(t, before, test.in.counts)
			}
		})
	}
}
