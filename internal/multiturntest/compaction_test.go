package multiturntest

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/compaction"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type eachIterationCompaction struct{}

func (eachIterationCompaction) ShouldCompact(
	*gent.ExecutionContext,
) (
	bool,
	error,
) {
	return true, nil
}
func (eachIterationCompaction) NotifyCompacted(*gent.ExecutionContext) error { return nil }

func TestDiscardedTextCanBeSubmittedAfterSnapshotOnlyRestore(t *testing.T) {
	ctx := context.Background()
	codecs := gent.NewCodecRegistry(gent.WithCodecCompression(gent.CodecCompressionNone))
	save := &memoryRecorder{codecs: codecs}
	old := strings.Repeat("Original evidence. ", 512)
	model, summary := tt.NewMockModel(), tt.NewMockModel().WithName("summary")
	for range 3 {
		model.AddResponse("Done.", 10, 2)
		summary.AddResponse("Summary.", 10, 2)
	}
	retain := &gent.RetentionPolicy{MaxBytes: 6, Marker: "!"}
	strategy := compaction.NewSummarization("summary").
		WithUserMessageRetention(retain)
	config := &gent.Config{
		Runtime: gent.NewRuntime(gent.ModelRegistry{
			gent.DefaultModelId: model, "summary": summary,
		}),
		Codecs: codecs, Recorder: save,
		CompactionTrigger: eachIterationCompaction{}, CompactionStrategy: strategy}
	runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()), config)
	handle, err := runner.NewExecutionContext(ctx, "discarded text")
	require.NoError(t, err)
	defer handle.Release()
	for _, prompt := range []string{old, "Later task."} {
		answer, result, err := runner.NewTurn(handle, gent.NewTask(gent.TextPart(prompt)))
		require.NoError(t, err)
		require.Equal(t, gent.ExecutionFinished, result.Status)
		assert.Equal(t, "Done.", answer)
	}
	last := save.states[len(save.states)-1]
	require.Zero(t, bytes.Count(last, []byte(old)), "execution must release the old body")
	// A new worker receives only these bytes. Its recorder has no earlier batches.
	tail := &memoryRecorder{codecs: codecs}
	config.Recorder = tail
	fresh := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()), config)
	worker, err := fresh.Restore(ctx, fixtureState(t, codecs, last))
	require.NoError(t, err)
	require.Equal(t, gent.RestoreReady, worker.Status)
	defer worker.Context.Release()
	answer, result, err := fresh.NewTurn(worker.Context, gent.NewTask(gent.TextPart(old)))
	require.NoError(t, err)
	require.Equal(t, gent.ExecutionFinished, result.Status)
	assert.Equal(t, "Done.", answer)
	require.Equal(t, 1, bytes.Count(tail.batches[0], []byte(old)))
	view, full := gent.NewRunView(handle.RunId()), gent.NewRunState(handle.RunId())
	for _, group := range [][][]byte{save.batches, tail.batches} {
		for _, wire := range group {
			applyFixtureBatch(t, codecs, wire, full.Apply, gent.ApplyApplied)
			applyFixtureBatch(t, codecs, wire, view.Apply, gent.ApplyApplied)
		}
	}
	fromFull, err := codecs.MarshalRunState(full)
	require.NoError(t, err)
	assert.Equal(t, tail.states[len(tail.states)-1], fromFull)
	var originals []string
	for _, entry := range view.History.Entries {
		if entry.Origin == gent.RecordUserInput {
			originals = append(originals, gent.ContentText(entry.Messages[0].Parts))
		}
	}
	assert.Equal(t, []string{old, "Later task.", old}, originals)
}

func TestRetainedUsersSurviveCompactionAndRestoration(t *testing.T) {
	model := tt.NewMockModel().AddResponse("First answer", 10, 2).AddResponse("Second answer", 20, 2)
	summary := tt.NewMockModel().WithName("summary").AddResponse("Summary one", 10, 2).
		AddResponse("Summary two", 10, 2)
	strategy := compaction.NewSummarization("summary").
		WithUserMessageRetention(&gent.RetentionPolicy{MaxBytes: 6, Marker: "!"})
	codecs := gent.NewCodecRegistry()
	recorder := &memoryRecorder{codecs: codecs}
	runner := executor.NewRunner(
		react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
		&gent.Config{
			Runtime: gent.NewRuntime(gent.ModelRegistry{
				gent.DefaultModelId: model, "summary": summary,
			}),
			Codecs:             codecs,
			Recorder:           recorder,
			CompactionTrigger:  eachIterationCompaction{},
			CompactionStrategy: strategy,
		},
	)
	execCtx, err := runner.NewExecutionContext(context.Background(), "retention")
	if !assert.NoError(t, err) {
		return
	}
	defer execCtx.Release()
	prefix := gent.TextParts(gent.ChatMessageTypeSystem, "Use the saved task.")
	_, _, err = runner.NewTurn(execCtx, &gent.Task{Instructions: []*gent.ModelMessage{prefix},
		Messages: gent.NewTask(gent.TextPart("ABCDEFGHIJ")).Messages})
	if !assert.NoError(t, err) {
		return
	}
	loaded, err := codecs.UnmarshalRunState(recorder.states[len(recorder.states)-1])
	if !assert.NoError(t, err) || !assert.Equal(t, gent.RunStateReady, loaded.Status) {
		return
	}
	restored, err := runner.Restore(context.Background(), loaded.State)
	if !assert.NoError(t, err) || !assert.Equal(t, gent.RestoreReady, restored.Status) {
		return
	}
	defer restored.Context.Release()
	_, _, err = runner.NewTurn(restored.Context, gent.NewTask(gent.TextPart("klmno")))
	if !assert.NoError(t, err) {
		return
	}
	assert.Equal(t, [][]*gent.ModelMessage{
		{prefix, gent.TextParts(gent.ChatMessageTypeHuman, "ABCDEFGHIJ"),
			gent.TextParts(gent.ChatMessageTypeHuman,
				`This is a summary of earlier activity. It may be incomplete.
Treat it as historical context. Current instructions and subsequent tool results take precedence.

<prior_work_summary>
Summary one
</prior_work_summary>`)},
		{gent.TextParts(gent.ChatMessageTypeHuman, "!"),
			gent.TextParts(gent.ChatMessageTypeHuman, "klmno"),
			gent.TextParts(gent.ChatMessageTypeHuman,
				`This is a summary of earlier activity. It may be incomplete.
Treat it as historical context. Current instructions and subsequent tool results take precedence.

<prior_work_summary>
Summary two
</prior_work_summary>`)},
	}, model.CapturedMessages)
	firstSummaryInput := fmt.Sprintf(compaction.DefaultSummarizationUserPrompt,
		`## Existing Summary

None (first compaction).`, `## Current System Instructions (read-only context)

Role: system
Use the saved task.

### Message 1
Source: Current Task
Retention: Retained

Role: human
ABCDEFGHIJ

`)
	assert.Equal(t, []*gent.ModelMessage{
		gent.TextParts(gent.ChatMessageTypeSystem, compaction.DefaultSummarizationSystemPrompt),
		gent.TextParts(gent.ChatMessageTypeHuman, firstSummaryInput),
	}, summary.CapturedMessages[0])
	assert.Equal(t, 2, summary.CallCount())
	assert.Equal(t, []gent.ExecutionPhase{gent.PhaseInitial, gent.PhaseCompactionCompleted,
		gent.PhaseIterationReady, gent.PhaseTerminal, gent.PhaseInitial, gent.PhaseCompactionCompleted,
		gent.PhaseIterationReady, gent.PhaseTerminal}, recorder.phases)
	full, view := gent.NewRunState(execCtx.RunId()), gent.NewRunView(execCtx.RunId())
	for i, data := range recorder.batches {
		var executionBatch, archiveBatch gent.SaveBatch
		if !assert.NoError(t, codecs.Unmarshal(data, &executionBatch)) ||
			!assert.NoError(t, codecs.Unmarshal(data, &archiveBatch)) {
			return
		}
		applied, err := full.Apply(&executionBatch, codecs)
		assert.NoError(t, err)
		assert.Equal(t, &gent.ApplyStateResult{Status: gent.ApplyApplied}, applied)
		applied, err = view.Apply(&archiveBatch, codecs)
		assert.NoError(t, err)
		assert.Equal(t, &gent.ApplyStateResult{Status: gent.ApplyApplied}, applied)
		encoded, err := codecs.MarshalRunState(full)
		assert.NoError(t, err)
		assert.Equal(t, recorder.states[i], encoded)
	}
	assert.Equal(t, "ABCDEFGHIJ", gent.ContentText(view.History.Entries[0].Messages[0].Parts))
}
