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
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/output"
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

func fixedCompaction(t *testing.T, name string, db *store) {
	t.Helper()
	saved, err := zip.OpenReader("../internal/multiturntest/testdata/storage/" + name)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, saved.Close()) })
	read := func(name string, value any) {
		file, err := saved.Open(name)
		require.NoError(t, err)
		require.NoError(t, json.NewDecoder(file).Decode(value))
		require.NoError(t, file.Close())
	}
	read("rows.json", &db.rows)
	db.snapshots = make([]*gent.StoredSnapshot, len(db.rows))
	for i, row := range db.rows {
		batch := row.Batch(t, db.registry)
		if batch.Checkpoint != nil && batch.Checkpoint.Phase == gent.PhaseCompactionCompleted {
			db.compacted = append(db.compacted, i+1)
		}
	}
	last := len(db.rows) - 1
	require.GreaterOrEqual(t, last, 1)
	read("latest.json", &db.snapshots[last])
	var earlier gent.StoredSnapshot
	read("earlier.json", &earlier)
	for i, row := range db.rows[:last] {
		if row.Receipt.LastEventSequenceNumber == earlier.EventNumber {
			db.snapshots[i] = &earlier
			return
		}
	}
	t.Fatal("The earlier snapshot has no matching receipt.")
}

func TestFixedCompactionReceipts(t *testing.T) {
	h := newHarness(t)
	_, _, db := rollingRunner(t, h, "carry", true)
	fixedCompaction(t, "v6-compaction.zip", db)
	require.Len(t, db.compacted, 2)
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
			human(first), human("Budget Rp5 million.").WithContextKey(memoryKey), human(second),
		}, original.Messages)
		answer, _, err := runner.Continue(execCtx)
		require.NoError(t, err)
		assert.Equal(t, "Done.", answer)
		// The first new call reads the saved assistant summary. The second reads a new user summary.
		assert.Equal(t, [][]string{
			wantSummary(id, 3, []int{3}, "carry", true, gent.ChatMessageTypeAI),
			wantSummary(id, 4, []int{4}, "carry", true, gent.ChatMessageTypeHuman),
		}, requestText(h.ModelRequests("summary")))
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
	strategy := compaction.NewSummarization("summary").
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
		{"system Rules.", "human " + contextBlock(memoryKey, 2, "M!"), "human First",
			"human " + summaryText(1)},
		{"human " + contextBlock(memoryKey, 3, "M!!"), "human First", "human Next",
			"human " + summaryText(2)},
		{"human First", "human Next", "human Last", "human " + contextBlock(memoryKey, 5, "N!"),
			"human " + summaryText(3)},
	}, requestText(h.ModelRequests(gent.DefaultModelId)))
	p := genttest.FromStoredBatches(t, db.registry, execCtx.RunId(), db.rows)
	assert.Equal(t, 3, p.RunView(t).Runtime.Stats().GetCounter(gent.SCCompactions))
}
