package genttest_test

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRecordedPagesAndAttachments(t *testing.T) {
	pdf := genttest.SamplePDF()
	task := gent.NewTask(gent.TextPart("Check."), gent.PDFPart(pdf))
	codecs := gent.NewCodecRegistry()
	usage := gent.GenerationInfo{InputTokens: 51, CachedInputTokens: 11,
		OutputTokens: 7, TotalTokens: 58, ResponseModel: "policy-1"}
	run := genttest.Record(t, genttest.Scenario{Task: task, Codecs: codecs, BatchCount: 37,
		Steps: genttest.Script{genttest.Answer{Text: "Approved.", Usage: usage,
			Call: gent.ModelCall{Id: "check", Model: "policy", Provider: "local"}}}})
	require.NoError(t, run.Err)
	assert.Equal(t, "Approved.", run.Value)
	rows := run.Rows()
	require.Len(t, rows, 37)
	assert.Nil(t, run.Prefix(0).RunState(t))
	assert.Nil(t, run.Prefix(0).RunStateSnapshotJSON(t))
	assert.Nil(t, run.Prefix(0).AcceptedTaskJSON(t))
	assert.Empty(t, run.Suffix(37).AcceptedEvents(t))
	reads := run.Files.Reads()
	submission, err := codecs.Marshal(task)
	require.NoError(t, err)
	assert.Equal(t, submission, run.SubmittedTaskJSON(t))
	var accepted *gent.Task
	require.NoError(t, codecs.Unmarshal(run.Prefix(1).AcceptedTaskJSON(t), &accepted))
	ref := accepted.Messages[0].Parts[1].(*gent.AttachmentRef)
	assert.Equal(t, gent.NewTask(gent.TextPart("Check."), ref), accepted)
	assert.Equal(t, run.RunId, ref.RunId)

	page := run.Prefix(32)
	assert.Equal(t, rows[:32], page.Rows())
	assert.Equal(t, page.Cursor(), run.Through(t, rows[31].Receipt.LastEventSequenceNumber).Cursor())
	view := page.RunView(t)
	display, err := codecs.MarshalRunViewDisplay(view)
	require.NoError(t, err)
	assert.Equal(t, display, page.RunViewDisplayJSON(t))
	load, err := codecs.UnmarshalRunState(page.RunStateSnapshotJSON(t))
	require.NoError(t, err)
	require.Equal(t, gent.RunStateReady, load.Status)
	assert.Equal(t, page.Cursor(), load.State.LastAppliedEventSequenceNumber())
	for i, row := range run.Suffix(31).Rows() {
		want := gent.ApplyApplied
		if i == 0 {
			want = gent.ApplyDuplicate
		}
		applied, err := load.State.ApplyStoredBatch(row.Document, &row.Receipt, codecs)
		require.NoError(t, err)
		require.Equal(t, &gent.ApplyStateResult{Status: want}, applied)
		applied, err = view.ApplyStoredBatch(row.Document, &row.Receipt, codecs)
		require.NoError(t, err)
		require.Equal(t, &gent.ApplyStateResult{Status: want}, applied)
	}
	recovered, err := codecs.MarshalRunState(load.State)
	require.NoError(t, err)
	assert.Equal(t, run.RunStateSnapshotJSON(t), recovered)
	display, err = codecs.MarshalRunViewDisplay(view)
	require.NoError(t, err)
	assert.Equal(t, run.RunViewDisplayJSON(t), display)
	assert.Equal(t, view.Activity[page.Cursor():], run.Suffix(32).AcceptedEvents(t))

	var calls []*gent.AfterModelCallEvent
	for _, event := range view.Activity {
		if call, ok := event.Payload.(*gent.AfterModelCallEvent); ok {
			calls = append(calls, call)
		}
	}
	require.Len(t, calls, 1)
	assert.Equal(t, "local", calls[0].Provider)
	assert.Equal(t, "policy", calls[0].Model)
	assert.Equal(t, "check", calls[0].ModelCallId)
	assert.Equal(t, &usage, calls[0].Response.Info)
	assert.Equal(t, reads, run.Files.Reads())
	reader, err := run.Files.Open(t.Context(), ref)
	require.NoError(t, err)
	body, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.NoError(t, reader.Close())
	assert.Equal(t, pdf, body)
	assert.Equal(t, append(reads, [2]string{ref.RunId, ref.Id}), run.Files.Reads())

	rows[0].Document[0] = 0
	assert.False(t, bytes.Equal(rows[0].Document, run.Rows()[0].Document))
}

func TestRowBatchOwnsDecodedValues(t *testing.T) {
	codecs := gent.NewCodecRegistry()
	run := genttest.Record(t, genttest.Scenario{Codecs: codecs})
	require.NoError(t, run.Err)
	for _, row := range run.Rows() {
		var want gent.SaveBatch
		require.NoError(t, codecs.Unmarshal(row.Document, &want))
		first, second := row.Batch(t, codecs), row.Batch(t, codecs)
		require.Equal(t, &want, first)
		first.BatchId = "changed"
		first.Events[0].RunId = "changed"
		first.Checkpoint.EventSequenceNumber = 0
		assert.Equal(t, &want, second)
		assert.Equal(t, &want, row.Batch(t, codecs))
		assert.Equal(t, want.Receipt(), row.Receipt)
	}
}

func TestScriptedOutcomes(t *testing.T) {
	failure := errors.New("worker interrupted")
	type input struct {
		steps  genttest.Script
		limits []gent.Limit
	}
	type expected struct {
		value  string
		status gent.ExecutionStatus
		reason gent.TerminationReason
		err    error
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	cases := []testCase{
		{"answer", input{steps: genttest.Script{genttest.Answer{Text: "Done"}}},
			expected{"Done", gent.ExecutionFinished, gent.TerminationSuccess, nil}},
		{"refusal", input{steps: genttest.Script{genttest.Refusal{Code: "policy", Text: "Declined"}}},
			expected{status: gent.ExecutionFinished, reason: gent.TerminationRefused}},
		{"stop", input{steps: genttest.Script{genttest.Stop{}, genttest.Answer{Text: "Later"}}},
			expected{status: gent.ExecutionPaused, reason: gent.TerminationStopped}},
		{"limit", input{genttest.Script{genttest.CommonEvent{Name: "checked"},
			genttest.Answer{Text: "Later"}},
			[]gent.Limit{{Type: gent.LimitExactKey, Key: gent.SCIterations, MaxValue: 1}}},
			expected{status: gent.ExecutionPaused, reason: gent.TerminationLimitExceeded}},
		{"unexpected error", input{steps: genttest.Script{genttest.Failure{Err: failure}}},
			expected{err: failure}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			run := genttest.Record(t, genttest.Scenario{Steps: tc.in.steps, Limits: tc.in.limits})
			assert.Equal(t, tc.want.value, run.Value)
			if tc.want.err != nil {
				assert.ErrorIs(t, run.Err, tc.want.err)
				assert.Nil(t, run.Result)
				assert.NotNil(t, run.RunState(t))
				return
			}
			require.NoError(t, run.Err)
			require.NotNil(t, run.Result)
			assert.Equal(t, tc.want.status, run.Result.Status)
			assert.Equal(t, tc.want.reason, run.Result.TerminationReason)
			if tc.want.reason == gent.TerminationRefused {
				assert.Equal(t, &gent.ModelRefusal{Code: "policy",
					Content: []gent.ContentPart{gent.TextPart("Declined")}}, run.Result.Refusal)
			}
		})
	}
}

func TestPagedInterruptedRunContinuesAfterRepair(t *testing.T) {
	fault := errors.New("worker interrupted")
	run := genttest.Record(t, genttest.Scenario{
		BatchCount: 37, Steps: genttest.Script{genttest.Failure{Err: fault}},
	})
	require.ErrorIs(t, run.Err, fault)
	require.Nil(t, run.Result)
	require.Len(t, run.Rows(), 37)
	worker := genttest.NewHarness(t, genttest.Script{genttest.Answer{Text: "Recovered."}})
	runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
		&gent.Config{Runtime: worker.Runtime()})
	restored, err := runner.Restore(t.Context(), run.RunState(t))
	require.NoError(t, err)
	require.Equal(t, gent.RestoreReady, restored.Status)
	defer restored.Context.Release()
	value, result, err := runner.Continue(restored.Context)
	require.NoError(t, err)
	assert.Equal(t, "Recovered.", value)
	assert.Equal(t, gent.ExecutionFinished, result.Status)
}
