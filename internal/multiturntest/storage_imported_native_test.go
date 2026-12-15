package multiturntest

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Gent v0.11.0 accepted a v4 batch after resuming an imported task. Its opaque checkpoint
// retained the earlier Go spelling of json.RawMessage, even in the snapshot taken during Save.
func TestReleasedV4ImportedNativeTask(t *testing.T) {
	wire, err := os.ReadFile("testdata/storage/v4-imported-native.zip")
	require.NoError(t, err)
	require.Equal(t, "a39bdbc13716ecf71536c73ac371d195fec182b233d56c39b58d12a2d9cedd4a",
		fmt.Sprintf("%x", sha256.Sum256(wire)))
	files, err := zip.NewReader(bytes.NewReader(wire), int64(len(wire)))
	require.NoError(t, err)
	tail := fixtureFile(t, files, "accepted-batch1")
	prior := gent.TextParts(gent.ChatMessageTypeAI, "Prior answer.")
	prior.Continuation = &gent.ProviderContinuation{Provider: "fixture",
		Items: []json.RawMessage{json.RawMessage(` { "text": "\u0041" } `)}}
	type input struct {
		snapshot, view string
		tail           bool
	}
	type expected struct {
		task         *gent.Task
		answer, next string
	}
	want := expected{&gent.Task{Messages: []*gent.ModelMessage{
		prior, gent.TextParts(gent.ChatMessageTypeHuman, "Continue the receipt."),
	}}, "Continued.", "New turn."}
	cases := []input{{"snapshot", "view", false}, {"snapshot", "view", true},
		{"accepted-state", "accepted-view", false}}
	for _, in := range cases {
		t.Run(fmt.Sprintf("%s/tail=%t", in.snapshot, in.tail), func(t *testing.T) {
			ctx := context.Background()
			codecs := gent.NewCodecRegistry()
			type other struct{ Label string }
			require.NoError(t, codecs.RegisterType("encoding/json/jsontext/Value", 1, other{}))
			state := fixtureState(t, codecs, fixtureFile(t, files, in.snapshot))
			var view gent.RunView
			require.NoError(t, codecs.Unmarshal(fixtureFile(t, files, in.view), &view))
			var batch gent.SaveBatch
			require.NoError(t, codecs.Unmarshal(tail, &batch))
			digest, err := gent.BatchDigest(&batch, codecs)
			require.NoError(t, err)
			require.Equal(t, batch.BatchId, digest)
			receipt := batch.Receipt()
			if in.tail {
				result, err := state.ApplyStoredBatch(tail, &receipt, codecs)
				require.NoError(t, err)
				assert.Equal(t, &gent.ApplyStateResult{Status: gent.ApplyApplied}, result)
				result, err = view.ApplyStoredBatch(tail, &receipt, codecs)
				require.NoError(t, err)
				assert.Equal(t, &gent.ApplyStateResult{Status: gent.ApplyApplied}, result)
			}
			if in.tail || in.snapshot == "accepted-state" {
				result, err := state.ApplyStoredBatch(tail, &receipt, codecs)
				require.NoError(t, err)
				assert.Equal(t, &gent.ApplyStateResult{Status: gent.ApplyDuplicate}, result)
				result, err = view.ApplyStoredBatch(tail, &receipt, codecs)
				require.NoError(t, err)
				assert.Equal(t, &gent.ApplyStateResult{Status: gent.ApplyDuplicate}, result)
			}
			recorder := &memoryRecorder{codecs: codecs}
			model := tt.NewMockModel().AddResponse(want.answer, 3, 2).AddResponse(want.next, 2, 3)
			runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
				&gent.Config{
					Runtime: tt.Runtime(model),
					Codecs:  codecs, Recorder: recorder})
			loaded, err := runner.Restore(ctx, state)
			require.NoError(t, err)
			require.Equal(t, gent.RestoreReady, loaded.Status, loaded.Detail)
			defer loaded.Context.Release()
			task, err := loaded.Context.Task()
			require.NoError(t, err)
			assert.Equal(t, want.task, task)
			value, result, err := runner.Continue(loaded.Context)
			require.NoError(t, err)
			require.Equal(t, gent.ExecutionFinished, result.Status)
			assert.Equal(t, want.answer, value)
			value, result, err = runner.NewTurn(loaded.Context, gent.NewTask(gent.TextPart("Next.")))
			require.NoError(t, err)
			require.Equal(t, gent.ExecutionFinished, result.Status)
			assert.Equal(t, want.next, value)
			for _, batch := range recorder.batches {
				applyFixtureBatch(t, codecs, batch, view.Apply, gent.ApplyApplied)
			}
		})
	}
}
