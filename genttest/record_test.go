package genttest_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/internal/tt"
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
	assert.Nil(t, run.Prefix(0).Outcome(t))
	assert.Nil(t, run.Prefix(0).StoredOutcome(t))
	assert.Empty(t, run.Suffix(37).AcceptedEvents(t))
	reads := run.Files.Reads()
	submission, err := codecs.Marshal(task)
	require.NoError(t, err)
	assert.Equal(t, submission, run.SubmittedTaskJSON(t))
	var accepted *gent.Task
	require.NoError(t, codecs.Unmarshal(run.Prefix(1).AcceptedTaskJSON(t), &accepted))
	refs := run.Prefix(1).Attachments(t)
	id := run.Files.Writes()[0].Id
	require.Equal(t, []*gent.AttachmentRef{tt.FileRef(t, id, "application/pdf", pdf)}, refs)
	ref := refs[0]
	assert.Equal(t, gent.NewTask(gent.TextPart("Check."), ref), accepted)

	page := run.Prefix(32)
	assert.Equal(t, rows[:32], page.Rows())
	assert.Nil(t, page.Outcome(t))
	assert.Nil(t, page.StoredOutcome(t))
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
	final := run.Through(t, run.Cursor())
	assert.Equal(t, view.Checkpoint.Outcome.Result, final.Outcome(t).Result)
	document := expectedOutcomeDocument(t, codecs, view.Checkpoint)
	assert.Equal(t, document, []byte(final.StoredOutcome(t).Document))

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
	assert.Equal(t, append(reads, ref.Id), run.Files.Reads())

	rows[0].Document[0] = 0
	assert.False(t, bytes.Equal(rows[0].Document, run.Rows()[0].Document))
}

func TestRecordedAttachmentPrefixes(t *testing.T) {
	pdf, image, report := genttest.SamplePDF(), []byte("image"), []byte("report")
	task := gent.NewTask(gent.TextPart("Compare."), gent.PDFPart(pdf), gent.PNGPart(image),
		gent.BytesPart("application/octet-stream", pdf))
	codecs := gent.NewCodecRegistry()
	run := genttest.Record(t, genttest.Scenario{Task: task, Codecs: codecs, Steps: genttest.Script{
		genttest.ToolCall{Name: "lookup", Result: []gent.ContentPart{
			gent.PDFPart(report), gent.PDFPart(pdf),
		}},
		genttest.Answer{Text: "The reports match."},
	}})
	require.NoError(t, run.Err)
	reads := run.Files.Reads()
	writes := run.Files.Writes()
	require.Len(t, writes, 5)
	first := tt.FileRef(t, writes[0].Id, "application/pdf", pdf)
	second := tt.FileRef(t, writes[1].Id, "image/png", image)
	third := tt.FileRef(t, writes[2].Id, "application/octet-stream", pdf)
	fourth := tt.FileRef(t, writes[3].Id, "application/pdf", report)
	fifth := tt.FileRef(t, writes[4].Id, "application/pdf", pdf)
	// Rebuild the same index from isolated stored rows. Tool files first become visible
	// when the result is accepted. Later model calls can repeat all five files.
	uploads := []*gent.AttachmentRef{first, second, third}
	tool := []*gent.AttachmentRef{fourth, fifth}
	all := []*gent.AttachmentRef{first, second, third, fourth, fifth}
	want := [][]*gent.AttachmentRef{uploads, nil, uploads, tool, tool, nil, all}
	rows := run.Rows()
	require.Len(t, rows, len(want))
	index := make(map[string]*gent.AttachmentRef)
	for i, row := range rows {
		refs := row.Batch(t, codecs).Attachments()
		assert.Equal(t, want[i], refs, "batch %d", i+1)
		for _, ref := range refs {
			index[ref.Id] = ref
		}
		accepted := run.Prefix(i + 1).Attachments(t)
		require.Len(t, index, len(accepted))
		for _, ref := range accepted {
			assert.Equal(t, ref, index[ref.Id])
		}
	}
	assert.Equal(t, reads, run.Files.Reads())
	admission := run.Prefix(1)
	type input struct{ prefix genttest.RunPrefix }
	type expected struct{ files []*gent.AttachmentRef }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, tc := range []testCase{
		{"empty", input{run.Prefix(0)}, expected{}},
		{"upload", input{admission}, expected{uploads}},
		{"after tool", input{run.Through(t, run.Cursor())},
			expected{all}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prefix := tc.input.prefix
			got := prefix.Attachments(t)
			require.Equal(t, tc.expected.files, got)
			view := prefix.RunView(t)
			for _, file := range got {
				assert.True(t, view.HasAttachment(file.Id))
				file.Id = "changed"
			}
			assert.Equal(t, tc.expected.files, prefix.Attachments(t))
			assert.Equal(t, reads, run.Files.Reads())
		})
	}
}

func TestRecordedToolAttachmentAppearsOnlyAfterAcceptance(t *testing.T) {
	pdf := genttest.SamplePDF()
	upload := genttest.Record(t, genttest.Scenario{Task: gent.NewTask(gent.PDFPart(pdf))})
	require.NoError(t, upload.Err)
	refs := upload.Prefix(1).Attachments(t)
	require.Len(t, refs, 1)
	run := genttest.Record(t, genttest.Scenario{
		Task: gent.NewTask(gent.TextPart(refs[0].Id)),
		Steps: genttest.Script{
			genttest.ToolCall{Name: "policy", Result: []gent.ContentPart{gent.PDFPart(pdf)}},
			genttest.Stop{},
		},
	})
	require.NoError(t, run.Err)
	require.Equal(t, gent.ExecutionPaused, run.Result.Status)
	reads := run.Files.Reads()
	assert.Nil(t, run.Prefix(1).Attachments(t))
	want := tt.FileRef(t, run.Files.Writes()[0].Id, "application/pdf", pdf)
	assert.Equal(t, []*gent.AttachmentRef{want}, run.Attachments(t))
	assert.Equal(t, reads, run.Files.Reads())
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
		value   string
		status  gent.ExecutionStatus
		reason  gent.TerminationReason
		err     error
		textErr string
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	const absent = "gent: saved outcome has no accepted typed value"
	cases := []testCase{
		{"answer", input{steps: genttest.Script{genttest.Answer{Text: "Done"}}},
			expected{value: "Done", status: gent.ExecutionFinished, reason: gent.TerminationSuccess}},
		{"refusal", input{steps: genttest.Script{genttest.Refusal{Code: "policy", Text: "Declined"}}},
			expected{status: gent.ExecutionFinished, reason: gent.TerminationRefused, textErr: absent}},
		{"stop", input{steps: genttest.Script{genttest.Stop{}, genttest.Answer{Text: "Later"}}},
			expected{status: gent.ExecutionPaused, reason: gent.TerminationStopped, textErr: absent}},
		{"limit", input{genttest.Script{genttest.CommonEvent{Name: "checked"},
			genttest.Answer{Text: "Later"}},
			[]gent.Limit{{Type: gent.LimitExactKey, Key: gent.SCIterations, MaxValue: 1}}},
			expected{status: gent.ExecutionPaused, reason: gent.TerminationLimitExceeded,
				textErr: absent}},
		{"unexpected error", input{steps: genttest.Script{genttest.Failure{Err: failure}}},
			expected{err: failure}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			codecs := gent.NewCodecRegistry()
			start := time.Now()
			run := genttest.Record(t, genttest.Scenario{
				Steps: tc.in.steps, Limits: tc.in.limits, Codecs: codecs,
			})
			assert.Equal(t, tc.want.value, run.Value)
			if tc.want.err != nil {
				assert.ErrorIs(t, run.Err, tc.want.err)
				assert.Nil(t, run.Result)
				assert.NotNil(t, run.RunState(t))
				assert.Nil(t, run.Outcome(t))
				assert.Nil(t, run.StoredOutcome(t))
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
			point := run.RunView(t).Checkpoint
			saved := point.Outcome
			require.NotNil(t, saved)
			assert.False(t, saved.CompletedAt.Before(start))
			document := expectedOutcomeDocument(t, codecs, point)
			stored := run.StoredOutcome(t)
			require.Equal(t, &gent.StoredOutcome{
				Document: document, Status: tc.want.status, TerminationReason: tc.want.reason,
				CompletedAt: saved.CompletedAt,
			}, stored)
			rows := run.Rows()
			last := rows[len(rows)-1].Batch(t, codecs)
			prepared, err := codecs.PrepareSave(last, nil, 0)
			require.NoError(t, err)
			assert.Equal(t, prepared.Outcome, stored)
			opened, err := codecs.OpenOutcome(stored.Document)
			require.NoError(t, err)
			outcome := run.Outcome(t)
			require.Equal(t, opened, outcome)
			assert.Equal(t, run.Result, outcome.Result)
			text, err := outcome.Text()
			assert.Equal(t, tc.want.value, text)
			if tc.want.textErr != "" {
				assert.Nil(t, saved.Value)
				assert.EqualError(t, err, tc.want.textErr)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestRecordedOutcomeOwnsSharedText(t *testing.T) {
	// The final batch can refer to text first saved at admission. A database reader has
	// only the outcome document and a fresh registry.
	text := strings.Repeat("Accepted reply. ", 1000)
	codecs := gent.NewCodecRegistry(gent.WithCodecCompression(gent.CodecCompressionNone))
	run := genttest.Record(t, genttest.Scenario{
		Task: gent.NewTask(gent.TextPart(text)), Codecs: codecs,
		Steps: genttest.Script{genttest.Answer{Text: text}},
	})
	require.NoError(t, run.Err)
	want := expectedOutcomeDocument(t, codecs, run.RunView(t).Checkpoint)
	first, second := run.StoredOutcome(t), run.StoredOutcome(t)
	require.NotNil(t, first)
	require.NotNil(t, second)
	clear(first.Document)
	assert.Equal(t, want, []byte(second.Document))
	assert.Equal(t, second, run.StoredOutcome(t))
	opened, err := gent.NewCodecRegistry().OpenOutcome(second.Document)
	require.NoError(t, err)
	got, err := opened.Text()
	require.NoError(t, err)
	assert.Equal(t, text, got)
	outcome := run.Outcome(t)
	require.NotNil(t, outcome)
	assert.Equal(t, opened.Result, outcome.Result)
	assert.NotSame(t, run.Result, outcome.Result)
	assert.NotSame(t, outcome.Result, run.Outcome(t).Result)
}

func TestRecordedOutcomeWithoutFullArchiveDocument(t *testing.T) {
	// The database stores batches and a separate outcome. Only the full view exceeds the limit.
	const limit = 128 * 1024
	codecs := gent.NewCodecRegistry(gent.WithCodecCompression(gent.CodecCompressionNone),
		gent.WithCodecLimits(gent.CodecLimits{MaxEncodedBytes: limit}))
	steps := genttest.Script{}
	for _, part := range []string{"first", "second", "third", "fourth"} {
		steps = append(steps, genttest.CommonEvent{Name: part, Data: strings.Repeat(part, 8000)})
	}
	steps = append(steps, genttest.Answer{Text: "Accepted reply"})
	run := genttest.Record(t, genttest.Scenario{Codecs: codecs, Steps: steps})
	require.NoError(t, run.Err)
	_, err := codecs.Marshal(run.RunView(t))
	require.EqualError(t, err, fmt.Sprintf("gent: encoded value exceeds %d bytes", limit))
	opened, err := codecs.OpenOutcome(run.StoredOutcome(t).Document)
	require.NoError(t, err)
	require.Equal(t, opened, run.Outcome(t))
	reply, err := opened.Text()
	require.NoError(t, err)
	assert.Equal(t, "Accepted reply", reply)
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

func expectedOutcomeDocument(
	t *testing.T, codecs *gent.CodecRegistry, point *gent.Checkpoint,
) []byte {
	t.Helper()
	saved := *point.Outcome
	data := point.Contexts[0].Extensions["data"]
	saved.LoopData = &data
	document, err := codecs.Marshal(&saved)
	require.NoError(t, err)
	return document
}
