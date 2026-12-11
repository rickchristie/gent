package trace

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestStitchEventSequenceNumbers(t *testing.T) {
	type input struct {
		last   int
		events []*Event
	}
	type expected struct {
		result StitchResult
		wire   string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	cases := []testCase{
		{"empty buffer", input{last: 4}, expected{
			StitchResult{Status: StitchStatusOK, SnapshotLastEventSequenceNumber: 4},
			`{
  "status": "ok",
  "snapshotLastEventSequenceNumber": 4
}`}},
		{"contiguous", input{4, []*Event{{EventSequenceNumber: 5}, {EventSequenceNumber: 6}}},
			expected{StitchResult{Status: StitchStatusOK, SnapshotLastEventSequenceNumber: 4,
				FirstBufferedEventSequenceNumber: 5}, `{
  "status": "ok",
  "snapshotLastEventSequenceNumber": 4,
  "firstBufferedEventSequenceNumber": 5
}`}},
		{"gap after saved head", input{4, []*Event{{EventSequenceNumber: 6}}},
			expected{StitchResult{Status: StitchStatusGap, SnapshotLastEventSequenceNumber: 4,
				FirstBufferedEventSequenceNumber: 6, MissingAfterEventSequenceNumber: 4,
				MissingBeforeEventSequenceNumber: 6}, `{
  "status": "gap",
  "snapshotLastEventSequenceNumber": 4,
  "firstBufferedEventSequenceNumber": 6,
  "missingAfterEventSequenceNumber": 4,
  "missingBeforeEventSequenceNumber": 6
}`}},
		{"gap inside buffer", input{4, []*Event{{EventSequenceNumber: 5}, {EventSequenceNumber: 7}}},
			expected{StitchResult{Status: StitchStatusGap, SnapshotLastEventSequenceNumber: 4,
				FirstBufferedEventSequenceNumber: 5, MissingAfterEventSequenceNumber: 5,
				MissingBeforeEventSequenceNumber: 7}, `{
  "status": "gap",
  "snapshotLastEventSequenceNumber": 4,
  "firstBufferedEventSequenceNumber": 5,
  "missingAfterEventSequenceNumber": 5,
  "missingBeforeEventSequenceNumber": 7
}`}},
		{"unsorted", input{4, []*Event{{EventSequenceNumber: 6}, {EventSequenceNumber: 5}}},
			expected{StitchResult{Status: StitchStatusUnsorted, SnapshotLastEventSequenceNumber: 4,
				FirstBufferedEventSequenceNumber: 6}, `{
  "status": "unsorted",
  "snapshotLastEventSequenceNumber": 4,
  "firstBufferedEventSequenceNumber": 6
}`}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			result := ValidateStitch(test.input.last, test.input.events)
			assert.Equal(t, test.expected.result, result)
			encoded, err := json.MarshalIndent(result, "", "  ")
			assert.NoError(t, err)
			assert.Equal(t, test.expected.wire, string(encoded))
		})
	}
}

func TestStitchPositionBounds(t *testing.T) {
	type input struct{ snapshot, first int }
	type expected struct {
		can    bool
		result StitchResult
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	for _, test := range []testCase{
		{"negative cursor", input{-1, 1}, expected{false, StitchResult{
			Status: StitchStatusInvalid, SnapshotLastEventSequenceNumber: -1}}},
		{"negative event", input{0, -2}, expected{false, StitchResult{
			Status: StitchStatusInvalid, FirstBufferedEventSequenceNumber: -2}}},
		{"zero event", input{0, 0}, expected{false, StitchResult{Status: StitchStatusInvalid}}},
		{"last event", input{math.MaxInt - 1, math.MaxInt}, expected{true, StitchResult{
			Status: StitchStatusOK, SnapshotLastEventSequenceNumber: math.MaxInt - 1,
			FirstBufferedEventSequenceNumber: math.MaxInt}}},
		{"overlap at last event", input{math.MaxInt, math.MaxInt}, expected{true, StitchResult{
			Status: StitchStatusOK, SnapshotLastEventSequenceNumber: math.MaxInt,
			FirstBufferedEventSequenceNumber: math.MaxInt}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			events := []*Event{{EventSequenceNumber: test.in.first}}
			assert.Equal(t, test.want.can, CanStitch(test.in.snapshot, test.in.first))
			assert.Equal(t, test.want.result, ValidateStitch(test.in.snapshot, events))
		})
	}
}
