package gent

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Use bytes from the released writer. Zeros alone would hide a reader that discards
// the four integers and inserts default values when it checks an old receipt.
func TestReleasedCallOptions(t *testing.T) {
	data, err := os.ReadFile("../multiturntest/testdata/storage/v6-call-options.json")
	require.NoError(t, err)
	codecs := NewCodecRegistry()
	var prior CallOptions
	require.NoError(t, codecs.Unmarshal(data, &prior))
	active := CallOptions{Model: "historical", MaxTokens: 120}
	retired := retiredCallOptions{CandidateCount: 3, N: 2, MinLength: 4, MaxLength: 500}
	wantPrior := active
	wantPrior.original = &retired
	require.Equal(t, wantPrior, prior)
	again, err := codecs.Marshal(prior)
	require.NoError(t, err)
	assert.Equal(t, data, again)

	current := NewModelCallRequest(nil, WithOptions(&prior)).Options
	assert.Equal(t, active, current)
	fixed, err := os.ReadFile("../multiturntest/testdata/storage/v6-call-options-v2.json")
	require.NoError(t, err)
	var loaded CallOptions
	require.NoError(t, codecs.Unmarshal(fixed, &loaded))
	assert.Equal(t, active, loaded)
	encoded, err := codecs.Marshal(current)
	require.NoError(t, err)
	assert.Equal(t, fixed, encoded)
	original, err := codecs.Encode(prior)
	require.NoError(t, err)
	require.Equal(t, 1, original.Version)
	var fields map[string]EncodedValue
	require.NoError(t, json.Unmarshal(original.Data, &fields))
	for _, name := range []string{"CandidateCount", "N", "MinLength", "MaxLength"} {
		_, exposed := reflect.TypeFor[CallOptions]().FieldByName(name)
		assert.False(t, exposed, name)
		delete(fields, name)
	}
	document, err := json.Marshal(fields)
	require.NoError(t, err)
	modern, err := codecs.Encode(current)
	require.NoError(t, err)
	assert.Equal(t, EncodedValue{Type: original.Type, Version: 2, Data: document}, modern)

	// A RunView can contain both versions. The layout chosen for the first request must
	// not affect later requests, including copies that go through the portable codec.
	type input struct{ options []CallOptions }
	type expected struct{ versions []int }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, tc := range []testCase{
		{"prior first", input{[]CallOptions{prior, current}}, expected{[]int{1, 2}}},
		{"current first", input{[]CallOptions{current, prior}}, expected{[]int{2, 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := codecs.Marshal(tc.input.options)
			require.NoError(t, err)
			var restored []CallOptions
			require.NoError(t, codecs.Unmarshal(raw, &restored))
			require.Equal(t, tc.input.options, restored)
			bounded := NewCodecRegistry(WithCodecLimits(CodecLimits{MaxEncodedBytes: 1 << 20}))
			for _, registry := range []*CodecRegistry{codecs, bounded} {
				copy, err := registry.Clone(restored)
				require.NoError(t, err)
				require.Equal(t, tc.input.options, copy)
				versions := []int{}
				for _, options := range copy.([]CallOptions) {
					component, err := registry.Encode(options)
					require.NoError(t, err)
					versions = append(versions, component.Version)
				}
				assert.Equal(t, tc.expected.versions, versions)
			}
		})
	}

	// The inspector shows the complete original request. New requests show active fields only.
	type request struct{ Options json.RawMessage }
	type payload struct{ Request request }
	type activity struct{ Payload payload }
	type archive struct{ Activity []activity }
	for _, options := range []CallOptions{prior, current} {
		view := NewRunView("archive")
		view.Activity = []*RecordedEvent{{Payload: &BeforeModelCallEvent{
			Request: &ModelCallRequest{Options: options},
		}}}
		display, err := codecs.MarshalRunViewDisplay(view)
		require.NoError(t, err)
		var shown archive
		require.NoError(t, json.Unmarshal(display, &shown))
		require.Len(t, shown.Activity, 1)
		var want any = active
		if options.original != nil {
			want = savedCallOptionsV1{active, retired}
		}
		expectedJSON, err := json.Marshal(want)
		require.NoError(t, err)
		assert.JSONEq(t, string(expectedJSON), string(shown.Activity[0].Payload.Request.Options))
	}
}
