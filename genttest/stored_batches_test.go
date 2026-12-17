package genttest_test

import (
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFromStoredBatches(t *testing.T) {
	type audit struct{ Order string }
	registry := func(t *testing.T) *gent.CodecRegistry {
		t.Helper()
		codecs := gent.NewCodecRegistry()
		require.NoError(t, codecs.RegisterType("test.audit", 1, audit{}))
		return codecs
	}
	run := genttest.Record(t, genttest.Scenario{
		Codecs: registry(t),
		Task:   gent.NewTask(gent.TextPart("Review."), gent.PDFPart(genttest.SamplePDF())),
		Steps: genttest.Script{
			genttest.CommonEvent{Name: "review", Data: audit{"order-7"}},
			genttest.Stop{},
		},
	})
	require.NoError(t, run.Err)
	type input struct{ rows []gent.StoredBatch }
	type expected struct{ prefix genttest.RunPrefix }
	type testCase struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []testCase{
		{"empty", input{nil}, expected{run.Prefix(0)}},
		{"admitted", input{run.Rows()[:1]}, expected{run.Prefix(1)}},
		{"paused", input{run.Rows()}, expected{run.RunPrefix}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := tc.want.prefix
			got := genttest.FromStoredBatches(t, registry(t), run.RunId, tc.in.rows)
			assert.Equal(t, want.Rows(), got.Rows())
			// A database reader can reuse its buffers, and the test can damage a copy.
			for _, rows := range [][]gent.StoredBatch{tc.in.rows, got.Rows()} {
				for i := range rows {
					rows[i].Document[0] = 0
					rows[i].Receipt = gent.BatchReceipt{}
				}
			}
			assert.Equal(t, want.Rows(), got.Rows())
			assert.Equal(t, want.Cursor(), got.Cursor())
			assert.Equal(t, want.AcceptedTaskJSON(t), got.AcceptedTaskJSON(t))
			assert.Equal(t, want.Attachments(t), got.Attachments(t))
			assert.Equal(t, want.AcceptedEvents(t), got.AcceptedEvents(t))
			assert.Equal(t, want.RunViewDisplayJSON(t), got.RunViewDisplayJSON(t))
			assert.Equal(t, want.RunStateSnapshotJSON(t), got.RunStateSnapshotJSON(t))
			assert.Equal(t, want.StoredOutcome(t), got.StoredOutcome(t))
			outcome := got.Outcome(t)
			if want.Outcome(t) == nil {
				assert.Nil(t, outcome)
				return
			}
			require.NotNil(t, outcome)
			assert.Equal(t, run.Result, outcome.Result)
		})
	}
}

func TestFromStoredBatchesAcrossTurns(t *testing.T) {
	h := genttest.NewHarness(t, genttest.Script{
		genttest.Answer{Text: "First reply."}, genttest.Answer{Text: "Yes."},
	})
	store := &testStore{codecs: gent.NewCodecRegistry()}
	runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
		&gent.Config{Runtime: h.Runtime(), Recorder: store, Codecs: store.codecs})
	execCtx, err := runner.NewExecutionContext(t.Context(), "Review order")
	require.NoError(t, err)
	defer execCtx.Release()
	first := gent.NewTask(gent.TextPart("Review this order."))
	second := gent.NewTask(gent.TextPart("Can I approve it?"))
	_, _, err = runner.NewTurn(execCtx, first)
	require.NoError(t, err)
	boundary := len(store.rows)
	_, _, err = runner.NewTurn(execCtx, second)
	require.NoError(t, err)

	reader := gent.NewCodecRegistry()
	type input struct{ count int }
	type expected struct {
		task  *gent.Task
		reply string
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []testCase{
		{"first answer", input{boundary}, expected{first, "First reply."}},
		{"next admission", input{boundary + 1}, expected{task: second}},
		{"second answer", input{len(store.rows)}, expected{second, "Yes."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := store.rows[:tc.in.count]
			got := genttest.FromStoredBatches(t, reader, execCtx.RunId(), rows)
			wantTask, err := reader.Marshal(tc.want.task)
			require.NoError(t, err)
			assert.Equal(t, wantTask, got.AcceptedTaskJSON(t))
			view := got.RunView(t)
			assert.Equal(t, execCtx.RunId(), view.RunId)
			assert.Equal(t, rows[len(rows)-1].Receipt.LastEventSequenceNumber,
				view.LastAppliedEventSequenceNumber)
			if tc.want.reply == "" {
				assert.Nil(t, got.Outcome(t))
				assert.Nil(t, got.StoredOutcome(t))
				return
			}
			outcome := got.Outcome(t)
			require.NotNil(t, outcome)
			reply, err := outcome.Text()
			require.NoError(t, err)
			assert.Equal(t, tc.want.reply, reply)
		})
	}
}
