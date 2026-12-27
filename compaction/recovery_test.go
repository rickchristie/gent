package compaction_test

import (
	"archive/zip"
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/compaction"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/format"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/output"
	"github.com/rickchristie/gent/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSaveInterruptsRefresh(t *testing.T) {
	type input struct{ committed bool }
	type expected struct{ remaining, dispatches int }
	type row struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []row{
		{"rejected", input{}, expected{4, 2}},
		{"committed without acknowledgment", input{true}, expected{2, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &renders{}
			w := refreshWorker(t, r)
			w.db.rejectPlan = !tc.in.committed
			w.db.losePlanAck = tc.in.committed
			answer, result, err := startRefresh(t, w)
			require.ErrorIs(t, err, stop)
			require.Empty(t, answer)
			require.Nil(t, result)
			require.Len(t, r.calls, 2)
			for _, start := range []int{0, 1, len(w.db.rows)} {
				callbacks := &renders{}
				fresh := refreshWorker(t, callbacks)
				state := load(t, fresh, w.db, len(w.db.rows), start)
				answer, _, err = fresh.runner.Resume(t.Context(), state)
				require.NoError(t, err)
				assert.Equal(t, "Done.", answer)
				require.Len(t, callbacks.calls, tc.want.remaining)
				assert.Len(t, fresh.h.ModelRequests("summary"), tc.want.dispatches)
				fresh.h.AssertAllResponsesUsed(t)
				all := slices.Concat(w.db.rows, fresh.db.rows)
				p := genttest.FromStoredBatches(t, fresh.db.registry, state.RunId(), all)
				view := p.RunView(t)
				assert.Equal(t, 2, view.Runtime.Stats().GetCounter(gent.SCCompactions))
				assert.Len(t, view.ToolCalls(), 2)
				var summaries []string
				for _, e := range view.History.Entries {
					if e.Kind == gent.HistorySummary {
						summaries = append(summaries, gent.ContentText(e.Messages[0].Parts))
					}
				}
				assert.Equal(t, []string{summaryText(1), summaryText(2)}, summaries)
			}
		})
	}
}

// The old writer combined the omission notice and a shortened message. Preserve that
// exact accepted request on Continue, then use a separate notice on the next compaction.
func TestLegacyCompaction(t *testing.T) {
	const path = "../internal/multiturntest/testdata/storage/v5-legacy-compaction.zip"
	saved, err := zip.OpenReader(path)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, saved.Close()) })
	file, err := saved.Open("prefix.json")
	require.NoError(t, err)
	var prefix struct {
		Rows            []gent.StoredBatch
		Earlier, Latest *gent.StoredSnapshot
	}
	require.NoError(t, json.NewDecoder(file).Decode(&prefix))
	require.NoError(t, file.Close())
	n := len(prefix.Rows)
	db := &store{rows: prefix.Rows, snapshots: make([]*gent.StoredSnapshot, n),
		registry: gent.NewCodecRegistry()}
	db.snapshots[0], db.snapshots[n-1] = prefix.Earlier, prefix.Latest
	for _, start := range []int{0, 1, n} {
		h := genttest.NewHarness(t, genttest.Script{
			genttest.ToolCall{Name: "check"}, genttest.ToolCall{Name: "check"},
			genttest.Answer{Text: "Done."},
		})
		h.ForModel("summary").Respond(genttest.Answer{Text: "S1"}, genttest.Answer{Text: "S2"})
		chain := toolchain.New().RegisterTool(gent.DefineTool("check", func(
			ctx context.Context, _ gent.LoopData, _ struct{},
		) (*gent.ToolExecutionResponse, error) {
			return &gent.ToolExecutionResponse{Status: gent.ToolExecuted, Instructions: "Good."}, nil
		}).MustBuild())
		next := &store{registry: gent.NewCodecRegistry()}
		require.NoError(t, chain.RegisterCodecs(next.registry))
		strategy := compaction.NewSummarization("summary", format.NewXML()).
			WithUserMessageRetention(&gent.RetentionPolicy{MaxBytes: 21, Marker: "[cut]"})
		r := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
			&gent.Config{
				Runtime: h.Runtime(), Recorder: next, Codecs: next.registry, ToolChain: chain,
				CompactionTrigger:  compaction.NewStatThresholdTrigger().OnCounter(gent.SCIterations, 1),
				CompactionStrategy: strategy,
			})
		state := load(t, &worker{db: next}, db, n, start)
		restored, err := r.Restore(t.Context(), state)
		require.NoError(t, err)
		require.Equal(t, gent.RestoreReady, restored.Status)
		execCtx := restored.Context
		task, err := execCtx.Task()
		require.NoError(t, err)
		assert.Equal(t, []*gent.ModelMessage{human("Historical quarterly updates")}, task.Messages)
		answer, _, err := r.Continue(execCtx)
		execCtx.Release()
		require.NoError(t, err)
		assert.Equal(t, "Done.", answer)
		h.AssertAllResponsesUsed(t)
		assert.Equal(t, [][]string{
			{"system Saved prefix.", "human [cut]uarterly updates", "ai " + summaryText(1)},
			{"system Saved prefix.", "human [cut]", "human uarterly updates", "ai " + summaryText(2)},
		}, requestText(h.ModelRequests(gent.DefaultModelId)))
		all := slices.Concat(db.rows, next.rows)
		view := genttest.FromStoredBatches(t, next.registry, state.RunId(), all).RunView(t)
		assert.Len(t, view.ToolCalls(), 2)
		assert.Equal(t, 2, view.Runtime.Stats().GetCounter(gent.SCCompactions))
	}
}

func TestFixedCompactionReceipts(t *testing.T) {
	const path = "../internal/multiturntest/testdata/storage/v5-compaction.zip"
	saved, err := zip.OpenReader(path)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, saved.Close()) })
	read := func(name string, value any) {
		file, err := saved.Open(name)
		require.NoError(t, err)
		require.NoError(t, json.NewDecoder(file).Decode(value))
		require.NoError(t, file.Close())
	}
	h := newHarness(t)
	_, _, db := rollingRunner(t, h, "carry", true)
	read("rows.json", &db.rows)
	db.snapshots = make([]*gent.StoredSnapshot, len(db.rows))
	for i, row := range db.rows {
		batch := row.Batch(t, db.registry)
		if batch.Checkpoint != nil && batch.Checkpoint.Phase == gent.PhaseCompactionCompleted {
			db.compacted = append(db.compacted, i+1)
		}
	}
	require.Len(t, db.compacted, 2)
	for i, name := range []string{"earlier.json", "latest.json"} {
		read(name, &db.snapshots[db.compacted[i]-1])
	}
	id := db.rows[0].Batch(t, db.registry).RunId
	prefix := genttest.FromStoredBatches(t, db.registry, id, db.rows)
	require.Len(t, prefix.RunView(t).ToolCalls(), 2)
	for _, start := range []int{0, db.compacted[0], db.compacted[1]} {
		h := newHarness(t)
		h.ForModel(gent.DefaultModelId).Respond(genttest.Answer{Text: "Next."})
		h.ForModel("summary").Respond(genttest.Answer{Text: "S5"})
		runner, _, next := rollingRunner(t, h, "carry", true)
		state := load(t, &worker{db: next}, db, len(db.rows), start)
		restored, err := runner.Restore(t.Context(), state)
		require.NoError(t, err)
		require.Equal(t, gent.RestoreReady, restored.Status)
		execCtx := restored.Context
		original, err := execCtx.Task()
		require.NoError(t, err)
		assert.Equal(t, []*gent.ModelMessage{
			human(first), human("private key stays local").WithContextKey(memoryKey), human(second),
		}, original.Messages)
		answer, _, err := runner.Continue(execCtx)
		require.NoError(t, err)
		assert.Equal(t, "Done.", answer)
		assert.Equal(t, [][]string{wantSummary(id, 3, []int{3}, "carry"),
			wantSummary(id, 4, []int{4}, "carry")}, requestText(h.ModelRequests("summary")))
		followup := gent.NewTask(gent.TextPart("Next?"))
		answer, _, err = runner.NewTurn(execCtx, followup)
		execCtx.Release()
		require.NoError(t, err)
		assert.Equal(t, "Next.", answer)
		h.AssertAllResponsesUsed(t)
		whole := genttest.FromStoredBatches(t, next.registry, id, slices.Concat(db.rows, next.rows))
		assert.Len(t, whole.RunView(t).ToolCalls(), 4)
	}
}

type eachTurn struct{}

func (eachTurn) ShouldCompact(execCtx *gent.ExecutionContext) (bool, error) { return true, nil }
func (eachTurn) NotifyCompacted(execCtx *gent.ExecutionContext) error       { return nil }

func TestActiveContextAcrossTurns(t *testing.T) {
	h := genttest.NewHarness(t, genttest.Script{genttest.Answer{Text: "1"},
		genttest.Answer{Text: "2"}, genttest.Answer{Text: "3"}})
	h.ForModel("summary").Respond(genttest.Answer{Text: "S1"}, genttest.Answer{Text: "S2"},
		genttest.Answer{Text: "S3"})
	var seen []string
	refresh := func(
		ctx context.Context, in *gent.ContextRefreshInput,
	) (*gent.ContextRefreshResult, error) {
		seen = append(seen, in.CurrentText)
		return &gent.ContextRefreshResult{Parts: []gent.ContentPart{
			gent.TextPart(in.CurrentText + "!"),
		}}, nil
	}
	strategy := compaction.NewSummarization("summary", format.NewXML()).
		WithContextRefresh(memoryKey, refresh)
	db := &store{registry: gent.NewCodecRegistry()}
	cfg := &gent.Config{Runtime: h.Runtime(), Codecs: db.registry, Recorder: db,
		CompactionTrigger: eachTurn{}, CompactionStrategy: strategy}
	runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()), cfg)
	execCtx, err := runner.NewExecutionContext(t.Context(), "multi")
	require.NoError(t, err)
	defer execCtx.Release()
	for _, task := range []*gent.Task{
		{Instructions: []*gent.ModelMessage{gent.TextParts(gent.ChatMessageTypeSystem, "Rules.")},
			Messages: []*gent.ModelMessage{human("M").WithContextKey(memoryKey), human("First")}},
		gent.NewTask(gent.TextPart("Next")),
		{Messages: []*gent.ModelMessage{human("Last"), human("N").WithContextKey(memoryKey)}},
	} {
		_, _, err := runner.NewTurn(execCtx, task)
		require.NoError(t, err)
	}
	h.AssertAllResponsesUsed(t)
	assert.Equal(t, []string{"M", "M!", "N"}, seen)
	assert.Equal(t, [][]string{
		{"system Rules.", "human M!", "human First", "ai " + summaryText(1)},
		{"human M!!", "human First", "human Next", "ai " + summaryText(2)},
		{"human First", "human Next", "human Last", "human N!", "ai " + summaryText(3)},
	}, requestText(h.ModelRequests(gent.DefaultModelId)))
	p := genttest.FromStoredBatches(t, db.registry, execCtx.RunId(), db.rows)
	assert.Equal(t, 3, p.RunView(t).Runtime.Stats().GetCounter(gent.SCCompactions))
}
