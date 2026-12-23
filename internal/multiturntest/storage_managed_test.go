package multiturntest

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFixedManagedRunRecovery(t *testing.T) {
	type input struct {
		capture string
		start   int
		head    int
	}
	type expected struct {
		state    string
		sequence int
		visits   int
		recovery int
		usage    gent.ModelUsage
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	data, err := os.ReadFile("testdata/storage/v5-managed.zip")
	require.NoError(t, err)
	const digest = "6aaa58baf444c49dcded84e395fad73ba5367d42c2d306cbebf82512d59478db"
	require.Equal(t, digest, fmt.Sprintf("%x", sha256.Sum256(data)))
	fixtures, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	require.NoError(t, err)
	runID := string(fixtureFile(t, fixtures, "run"))
	lines := make([][]byte, 11)
	for i := range lines {
		lines[i] = fixtureFile(t, fixtures, fmt.Sprint("batch", i+1))
	}
	var first gent.SaveBatch
	require.NoError(t, gent.NewCodecRegistry().Unmarshal(lines[0], &first))
	turnID := first.Events[0].TurnId
	toolReady := expected{"state3", 7, 1, 1, gent.ModelUsage{}}
	paused := expected{"state10", 16, 2, 0, gent.ModelUsage{}}
	finished := expected{"state11", 26, 3, 0, gent.ModelUsage{InputTokens: 3, OutputTokens: 1}}
	for _, test := range []testCase{
		{"unfinished external operation", input{"state3", 3, 3}, toolReady},
		{"paused from batches", input{"", 0, 10}, paused},
		{"paused from capture with tail", input{"state3", 3, 10}, paused},
		{"paused from latest capture", input{"state10", 10, 10}, paused},
		{"finished from batches", input{"", 0, 11}, finished},
		{"finished from capture with tail", input{"state10", 10, 11}, finished},
		{"finished from latest capture", input{"state11", 11, 11}, finished},
	} {
		t.Run(test.name, func(t *testing.T) {
			codecs := gent.NewCodecRegistry()
			store := &matrixStore{codecs: codecs, replay: matrixTail}
			// The external system still has the first write. Recovery must inspect it once
			// only if the saved state precedes its accepted recovery evidence.
			external := &matrixExternal{crashed: true, paused: true,
				calls: map[string]int{runID + ":root:tool:1": 1}}
			runner := matrixRunner(t, store, external, true)
			state := gent.NewRunState(runID)
			if test.input.capture != "" {
				state = fixtureState(t, codecs, fixtureFile(t, fixtures, test.input.capture))
			}
			for _, line := range lines[test.input.start:test.input.head] {
				applyFixtureBatch(t, codecs, line, state.Apply, gent.ApplyApplied)
			}
			applyFixtureBatch(t, codecs, lines[test.input.head-1], state.Apply, gent.ApplyDuplicate)
			oldState := fixtureFile(t, fixtures, test.expected.state)
			assert.Equal(t, fixtureState(t, codecs, oldState), state)
			assert.Equal(t, test.expected.sequence, state.LastAppliedEventSequenceNumber())
			// The matrix adapter supplies no identifiers. Its first response has zero tokens.
			usage := test.expected.usage
			tokens := usage.InputTokens + usage.OutputTokens
			assert.Equal(t, tokens, state.Stats().GetCounter(gent.SCTotalTokens))
			assert.Equal(t, []gent.StatModel{{}}, state.Stats().Models())
			assert.Equal(t, []gent.ModelUsage{usage}, gent.ModelUsages(state.Stats()))
			assert.Equal(t, []gent.ModelUsage{usage}, gent.TurnModelUsages(state.Stats()))
			restored, err := runner.Restore(context.Background(), state)
			require.NoError(t, err)
			require.Equal(t, gent.RestoreReady, restored.Status, restored.Detail)
			execCtx := restored.Context
			defer execCtx.Release()
			assert.Equal(t, runID, execCtx.RunId())
			assert.Equal(t, turnID, execCtx.TurnId())
			data := &matrixData{Name: "original", Visits: test.expected.visits, Resets: 1,
				Compacted: test.input.head >= 10, Tags: []string{"first", "second"},
				Counts: map[string]int{"kept": 7, "local": test.expected.visits, "zero": 0}}
			data.Nested.Enabled = true
			assert.Equal(t, data, execCtx.Data())
			task, err := execCtx.Task()
			require.NoError(t, err)
			assert.Equal(t, gent.NewTask(gent.TextPart("Save two records and report.")), task)

			wantWork := matrixWork{Calls: map[string]int{runID + ":root:tool:1": 1}}
			assert.Equal(t, wantWork, external.work())
			done := &gent.ExecutionResult{Status: gent.ExecutionFinished, TurnId: turnID,
				TerminationReason: gent.TerminationSuccess, Output: []gent.ContentPart{gent.TextPart("Done")}}
			var value string
			var result *gent.ExecutionResult
			if test.input.head == 11 {
				value, result, err = runner.GetLastTurnResult(execCtx)
				require.NoError(t, err)
				assert.Equal(t, "Done", value)
				assert.Equal(t, done, result)
				assert.Equal(t, wantWork, external.work())
				value, result, err = runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Follow up.")))
				require.NoError(t, err)
				require.NotEqual(t, turnID, result.TurnId)
				done.TurnId = result.TurnId
			} else {
				value, result, err = runner.Continue(execCtx)
				require.NoError(t, err)
			}
			assert.Equal(t, "Done", value)
			assert.Equal(t, done, result)
			wantWork.Models, wantWork.Recovery = 1, test.expected.recovery
			assert.Equal(t, wantWork, external.work())
			// Replay the complete tail against the fixed prefix, including its original receipts.
			require.NotEmpty(t, store.batches)
			replayed := fixtureState(t, codecs, oldState)
			for _, batch := range store.batches {
				applyFixtureBatch(t, codecs, batch, replayed.Apply, gent.ApplyApplied)
			}
			assert.Equal(t, fixtureState(t, codecs, store.states[len(store.states)-1]), replayed)
			assert.Equal(t, []gent.StatModel{{}}, replayed.Stats().Models())
			turn := gent.ModelUsage{InputTokens: 3, OutputTokens: 1}
			usage.InputTokens += turn.InputTokens
			usage.OutputTokens += turn.OutputTokens
			assert.Equal(t, []gent.ModelUsage{usage}, gent.ModelUsages(replayed.Stats()))
			assert.Equal(t, []gent.ModelUsage{turn}, gent.TurnModelUsages(replayed.Stats()))
			assert.Equal(t, usage, gent.UsageFor(replayed.Stats(), "", ""))
			assert.Equal(t, tokens+4, replayed.Stats().GetCounter(gent.TotalTokensFor("", "")))
			assert.Equal(t, tokens+4, replayed.Stats().GetCounter(gent.SCTotalTokens))
		})
	}
}
