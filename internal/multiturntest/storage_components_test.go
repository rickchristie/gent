package multiturntest

import (
	"archive/zip"
	"bytes"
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

// Retain the restore input so a worker can update its JSON in place. This must never change
// Gent's copy of the accepted checkpoint, including the prefix used to encode the next batch.
type fixtureMemory struct{ body json.RawMessage }

func (*fixtureMemory) ResetTurn()             {}
func (*fixtureMemory) CheckpointType() string { return "test.memory" }
func (*fixtureMemory) CheckpointVersion() int { return 1 }

func (m *fixtureMemory) SaveCheckpointState() (*gent.EncodedValue, error) {
	return &gent.EncodedValue{Type: m.CheckpointType(), Version: 1, Data: m.body}, nil
}

func (m *fixtureMemory) RestoreCheckpointState(saved *gent.EncodedValue) error {
	m.body = saved.Data
	return nil
}

func TestFixedCheckpointComponents(t *testing.T) {
	data, err := os.ReadFile("testdata/storage/v6-components.zip")
	require.NoError(t, err)
	require.Equal(t, "28774d5537319279fdcbb38de79758d14b3c97c29b241ea91c7e94a4f045f888",
		fmt.Sprintf("%x", sha256.Sum256(data)))
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	require.NoError(t, err)
	codecs := gent.NewCodecRegistry()
	files := []string{"batch1", "batch2", "batch3"}
	var first gent.SaveBatch
	require.NoError(t, codecs.Unmarshal(fixtureFile(t, archive, files[0]), &first))
	original := first.Checkpoint.Contexts[0].Extensions["data"].Value
	type input struct {
		start, end int
		snapshot   string
		change     bool
	}
	type expected struct {
		completed bool
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, tc := range []testCase{
		{"admission", input{0, 1, "", false}, expected{}},
		{"reference batch", input{0, 2, "", true}, expected{}},
		{"snapshot and reference tail", input{1, 2, "state1", false}, expected{}},
		{"standalone snapshot", input{2, 2, "state2", true}, expected{}},
		{"completed", input{2, 3, "state2", false}, expected{true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := tc.input
			state := gent.NewRunState(first.RunId)
			if in.snapshot != "" {
				state = fixtureState(t, codecs, fixtureFile(t, archive, in.snapshot))
			}
			view := gent.NewRunView(first.RunId)
			for i, name := range files[:in.end] {
				wire := fixtureFile(t, archive, name)
				applyFixtureBatch(t, codecs, wire, view.Apply, gent.ApplyApplied)
				applyFixtureBatch(t, codecs, wire, view.Apply, gent.ApplyDuplicate)
				if i >= in.start {
					applyFixtureBatch(t, codecs, wire, state.Apply, gent.ApplyApplied)
				}
				assert.Equal(t, original, view.Checkpoint.Contexts[0].Extensions["data"].Value)
			}
			if in.end == 2 {
				point := fixtureFile(t, archive, "state2")
				assert.Equal(t, fixtureState(t, codecs, point), state)
			}

			recorder := &memoryRecorder{codecs: codecs}
			model := tt.NewMockModel().AddResponse("Read.", 3, 2)
			runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
				&gent.Config{Runtime: tt.Runtime(model), Codecs: codecs, Recorder: recorder,
					NewLoopData: func() gent.LoopData { return &fixtureMemory{} }})
			handle, err := runner.Restore(t.Context(), state)
			require.NoError(t, err)
			require.Equal(t, gent.RestoreReady, handle.Status, handle.Detail)
			execCtx := handle.Context
			defer execCtx.Release()
			memory := execCtx.Data().(*fixtureMemory)
			require.Equal(t, original.Data, memory.body)
			want := original
			if in.change {
				memory.body[1] = '!'
				want.Data = bytes.Clone(original.Data)
				want.Data[1] = '!'
			}
			var answer string
			var result *gent.ExecutionResult
			if tc.expected.completed {
				last, _, err := runner.GetLastTurnResult(execCtx)
				require.NoError(t, err)
				assert.Equal(t, "Done", last)
				answer, result, err = runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Next")))
			} else {
				answer, result, err = runner.Continue(execCtx)
			}
			require.NoError(t, err)
			assert.Equal(t, "Read.", answer)
			assert.Equal(t, gent.ExecutionFinished, result.Status)
			require.NotEmpty(t, recorder.batches)
			for _, wire := range recorder.batches {
				applyFixtureBatch(t, codecs, wire, view.Apply, gent.ApplyApplied)
				assert.Equal(t, want, view.Checkpoint.Contexts[0].Extensions["data"].Value)
			}
		})
	}
}

// The queue and standalone outcome each carry a complete private checkpoint.
// Test the fixed bytes directly, without rewriting their documents.
func TestFixedLoopDataDocuments(t *testing.T) {
	files := os.DirFS("testdata/storage")
	taskBytes := fixtureFile(t, files, "v6-memory-task.json")
	outcomeBytes := fixtureFile(t, files, "v6-memory-outcome.json")
	require.Equal(t, "f7325a1097fce84a61ec7192b5ae71766f7fa9c7be03071a347d407ab78918b0",
		fmt.Sprintf("%x", sha256.Sum256(taskBytes)))
	require.Equal(t, "46fbaaeb9f2d7409d439a68551eba3ed2b4328530fe1534811f783f063b9ba67",
		fmt.Sprintf("%x", sha256.Sum256(outcomeBytes)))
	codecs, err := gent.NewConfiguredCodecRegistry(gent.LoopDataCodec(func() gent.LoopData {
		return new(fixtureMemory)
	}))
	require.NoError(t, err)
	var task gent.Task
	require.NoError(t, codecs.Unmarshal(taskBytes, &task))
	model := tt.NewMockModel().AddResponse("Read.", 3, 2)
	runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
		&gent.Config{Codecs: codecs, Runtime: tt.Runtime(model)})
	execCtx, err := runner.NewExecutionContext(t.Context(), "fixed queue")
	require.NoError(t, err)
	defer execCtx.Release()
	answer, _, err := runner.NewTurn(execCtx, &task)
	require.NoError(t, err)
	assert.Equal(t, "Read.", answer)
	want := &fixtureMemory{body: json.RawMessage(`{"notes":["private"]}`)}
	assert.Equal(t, want, execCtx.Data())
	opened, err := gent.NewCodecRegistry().OpenOutcome(outcomeBytes)
	require.NoError(t, err)
	answer, err = opened.Text()
	require.NoError(t, err)
	assert.Equal(t, "Accepted.", answer)
	restored := new(fixtureMemory)
	require.NoError(t, opened.RestoreLoopData(restored))
	assert.Equal(t, want, restored)
}
