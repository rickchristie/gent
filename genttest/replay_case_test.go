package genttest_test

import (
	"fmt"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/genttest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Capture the fatal diagnostic without stopping the test that checks a rejected fixture.
type rejectedFixture struct{ testing.TB }

func (rejectedFixture) Fatalf(format string, args ...any) {
	panic(fmt.Sprintf(format, args...))
}

func TestReplayCasesPreserveTargets(t *testing.T) {
	type expected struct {
		view, state gent.ApplyStateStatus
		reason      gent.ApplyFailureReason
		operation   bool
	}
	type input struct{ fault genttest.ReplayFault }
	type testCase struct {
		in   input
		want expected
	}
	invalid := func(reason gent.ApplyFailureReason) expected {
		return expected{gent.ApplyInvalid, gent.ApplyInvalid, reason, false}
	}
	incompatible := func(reason gent.ApplyFailureReason) expected {
		return expected{gent.ApplyIncompatible, gent.ApplyIncompatible, reason, false}
	}
	conflict := expected{view: gent.ApplyCursorConflict, state: gent.ApplyCursorConflict}
	cases := []testCase{
		{input{genttest.UnknownCodec}, incompatible(gent.ApplyReasonCodecUnavailable)},
		{input{genttest.UnsupportedFormat}, incompatible(gent.ApplyReasonUnsupportedFormat)},
		{input{genttest.NewerRunSchema}, incompatible(gent.ApplyReasonUnsupportedRunSchema)},
		{input{genttest.UnsupportedCheckpoint}, incompatible(gent.ApplyReasonUnsupportedCheckpoint)},
		{input{genttest.WrongRun}, invalid(gent.ApplyReasonInvalidData)},
		{input{genttest.ReceiptIDMismatch}, invalid(gent.ApplyReasonReceiptMismatch)},
		{input{genttest.ReceiptStartMismatch}, invalid(gent.ApplyReasonReceiptMismatch)},
		{input{genttest.ReceiptEndMismatch}, invalid(gent.ApplyReasonReceiptMismatch)},
		{input{genttest.Gap}, conflict}, {input{genttest.Overlap}, conflict},
		{input{genttest.DamagedJSON}, invalid(gent.ApplyReasonInvalidData)},
		{input{genttest.DamagedDigest}, invalid(gent.ApplyReasonInvalidData)},
		{input{genttest.CodecLimit}, invalid(gent.ApplyReasonInvalidData)},
		{input{genttest.DecodeError}, expected{operation: true}},
		{input{genttest.ReceiptEncodeError}, expected{operation: true}},
		{input{genttest.Duplicate}, expected{view: gent.ApplyDuplicate, state: gent.ApplyDuplicate}},
		{input{genttest.OlderDuplicate}, expected{view: gent.ApplyDuplicate,
			state: gent.ApplyReceiptRequired}},
	}
	for _, tc := range cases {
		t.Run(string(tc.in.fault), func(t *testing.T) {
			c := genttest.ReplayCase(t, tc.in.fault)
			assert.NotEmpty(t, c.OriginalReceipt.BatchId)
			assert.Positive(t, c.OriginalReceipt.FirstEventSequenceNumber)
			assert.GreaterOrEqual(t, c.OriginalReceipt.LastEventSequenceNumber,
				c.OriginalReceipt.FirstEventSequenceNumber)
			assert.Equal(t, max(c.Prefix.Cursor(), c.OriginalReceipt.LastEventSequenceNumber),
				c.AcceptedCursor)
			if tc.in.fault == genttest.OlderDuplicate {
				assert.Greater(t, c.AcceptedCursor, c.OriginalReceipt.LastEventSequenceNumber)
			}
			view, state := gent.NewRunView(c.RunId), gent.NewRunState(c.RunId)
			// The same reader that fails on the candidate must accept the application's DB prefix.
			for _, row := range c.Prefix.Rows() {
				expected := &gent.ApplyStateResult{Status: gent.ApplyApplied}
				applied, err := view.ApplyStoredBatch(row.Document, &row.Receipt, c.Reader)
				require.NoError(t, err)
				require.Equal(t, expected, applied)
				applied, err = state.ApplyStoredBatch(row.Document, &row.Receipt, c.Reader)
				require.NoError(t, err)
				require.Equal(t, expected, applied)
			}
			wire := gent.NewCodecRegistry()
			beforeView, err := wire.Marshal(view)
			require.NoError(t, err)
			beforeState, err := wire.MarshalRunState(state)
			require.NoError(t, err)
			check := func(result *gent.ApplyStateResult, err error,
				status gent.ApplyStateStatus, want genttest.ReplayExpectation,
			) {
				t.Helper()
				if tc.want.operation {
					require.NotNil(t, want.Err)
					assert.ErrorIs(t, err, want.Err)
					assert.Nil(t, result)
					return
				}
				require.NoError(t, err)
				require.NotNil(t, result)
				assert.Equal(t, genttest.ReplayExpectation{Status: status, Reason: tc.want.reason}, want)
				assert.Equal(t, status, result.Status)
				assert.Equal(t, tc.want.reason, result.Reason)
			}
			result, err := view.ApplyStoredBatch(c.Row.Document, &c.Row.Receipt, c.Reader)
			check(result, err, tc.want.view, c.WantView)
			result, err = state.ApplyStoredBatch(c.Row.Document, &c.Row.Receipt, c.Reader)
			check(result, err, tc.want.state, c.WantState)
			// A stored prefix must reject the same row before exposing its cursor or outcome.
			rows := append(c.Prefix.Rows(), c.Row)
			want := fmt.Sprintf("genttest: replay run %q row %d batch %q: ",
				c.RunId, len(rows), c.Row.Receipt.BatchId)
			if tc.want.operation {
				want += err.Error()
			} else {
				want += string(tc.want.state)
				if result.Detail != "" {
					want += ": " + result.Detail
				}
			}
			assert.PanicsWithValue(t, want, func() {
				genttest.FromStoredBatches(rejectedFixture{t}, c.Reader, c.RunId, rows)
			})
			afterView, err := wire.Marshal(view)
			require.NoError(t, err)
			assert.Equal(t, beforeView, afterView)
			afterState, err := wire.MarshalRunState(state)
			require.NoError(t, err)
			assert.Equal(t, beforeState, afterState)
		})
	}
}

func TestReceiptFaultsKeepOriginalRange(t *testing.T) {
	type input struct{ fault genttest.ReplayFault }
	type expected struct {
		id                   string
		startDelta, endDelta int
	}
	type testCase struct {
		in   input
		want expected
	}
	for _, tc := range []testCase{
		{input{genttest.ReceiptIDMismatch}, expected{id: "different-receipt"}},
		{input{genttest.ReceiptStartMismatch}, expected{startDelta: 1}},
		{input{genttest.ReceiptEndMismatch}, expected{endDelta: -1}},
	} {
		t.Run(string(tc.in.fault), func(t *testing.T) {
			c := genttest.ReplayCase(t, tc.in.fault)
			original := c.Row.Batch(t, c.Reader).Receipt()
			require.Equal(t, original, c.OriginalReceipt)
			assert.Equal(t, original.LastEventSequenceNumber, c.AcceptedCursor)
			assert.Equal(t, c.Prefix.Cursor()+1, original.FirstEventSequenceNumber)
			index := original
			if tc.want.id != "" {
				index.BatchId = tc.want.id
			}
			index.FirstEventSequenceNumber += tc.want.startDelta
			index.LastEventSequenceNumber += tc.want.endDelta
			assert.Equal(t, index, c.Row.Receipt)
			// Repair just the index and verify that the document still extends the archive.
			view := c.Prefix.RunView(t)
			result, err := view.ApplyStoredBatch(c.Row.Document, &original, c.Reader)
			require.NoError(t, err)
			assert.Equal(t, &gent.ApplyStateResult{Status: gent.ApplyApplied}, result)
			assert.Equal(t, c.AcceptedCursor, view.LastAppliedEventSequenceNumber)
		})
	}
}
