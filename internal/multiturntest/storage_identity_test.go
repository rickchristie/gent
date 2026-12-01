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

// The Recorder sees an expanded task. A reader of its isolated tail sees the same receipt
// with references to earlier text. Copying both together must preserve each representation.
func TestCloneKeepsLiveAndDetachedFormsOfOneBatch(t *testing.T) {
	codecs := gent.NewCodecRegistry(gent.WithCodecLimits(gent.CodecLimits{MaxEncodedBytes: 1 << 20}))
	var live *gent.SaveBatch
	save := &memoryRecorder{codecs: codecs, afterSave: func(batch *gent.SaveBatch) { live = batch }}
	model := tt.NewMockModel().AddResponse("Reviewed.", 10, 2)
	runner := executor.NewRunner(react.NewAgent(model), &gent.Config{Codecs: codecs, Recorder: save})
	execCtx, err := runner.NewExecutionContext(context.Background(), t.Name())
	require.NoError(t, err)
	defer execCtx.Release()
	_, result, err := runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Review this request.")))
	require.NoError(t, err)
	require.Equal(t, gent.ExecutionFinished, result.Status)
	wire := save.batches[len(save.batches)-1]
	var detached gent.SaveBatch
	require.NoError(t, codecs.Unmarshal(wire, &detached))
	require.NotEqual(t, live.Checkpoint.Contexts[0].Task, detached.Checkpoint.Contexts[0].Task)
	original := [2]*gent.SaveBatch{live, &detached}
	value, err := codecs.Clone(original)
	require.NoError(t, err)
	for i, copy := range value.([2]*gent.SaveBatch) {
		assert.Equal(t, original[i].Checkpoint.Contexts[0].Task, copy.Checkpoint.Contexts[0].Task)
		digest, err := gent.BatchDigest(copy, codecs)
		require.NoError(t, err)
		assert.Equal(t, live.BatchId, digest)
		data, err := codecs.Marshal(copy)
		require.NoError(t, err)
		assert.Equal(t, wire, data)
	}
}

// These two files came from the released v0.10.1 writer. Each toolchain used a different
// declaration for the same native JSON type. Keep both original envelopes and their digests.
func TestV3NativeTypeIdentity(t *testing.T) {
	type input struct{ file string }
	type expected struct{ native gent.ProviderContinuation }
	want := expected{gent.ProviderContinuation{Provider: "fixture", Items: []json.RawMessage{
		json.RawMessage(`{"test":"exact native content"}`),
	}}}
	for _, in := range []input{{"v3-native-go124.json"}, {"v3-native-go127.json"}} {
		t.Run(in.file, func(t *testing.T) {
			data, err := os.ReadFile("testdata/storage/" + in.file)
			require.NoError(t, err)
			var native gent.ProviderContinuation
			require.NoError(t, gent.NewCodecRegistry().Unmarshal(data, &native))
			assert.Equal(t, want.native, native)
		})
	}
}

// The fixed run contains a PDF task, a typed image output, and an exact native image item.
// Replay and inspection must work before the application's file service has any objects.
func TestFixedFileReferencesAndNativeEvidence(t *testing.T) {
	const name = "testdata/storage/v4-files.zip"
	const digest = "883f8e3e30cbabe96faa2ec44ebe55c303aeffaa5e666ff483fc7e00d3b93570"
	data, err := os.ReadFile(name)
	require.NoError(t, err)
	require.Equal(t, digest, fmt.Sprintf("%x", sha256.Sum256(data)))
	fixture, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	require.NoError(t, err)
	run := string(v3File(t, fixture, "run"))
	image := v3File(t, fixture, "output.png")
	imageRef := tt.FileRef(run, "image/png", image)
	pdf := tt.FileRef(run, "application/pdf", v3File(t, fixture, "input.pdf"))
	task := gent.NewTask(gent.TextPart("Read the PDF."), pdf)
	type input struct {
		path string
		head int
	}
	for _, in := range []input{{"full replay", 0}, {"saved prefix", 1}, {"latest", 3}} {
		t.Run(in.path, func(t *testing.T) {
			ctx := context.Background()
			files := tt.Files()
			codecs := gent.NewCodecRegistry()
			state, view := gent.NewRunState(run), gent.NewRunView(run)
			if in.head > 0 {
				state = v3State(t, codecs, v3File(t, fixture, fmt.Sprint("state", in.head)))
				require.NoError(t, codecs.Unmarshal(v3File(t, fixture, fmt.Sprint("view", in.head)), view))
			}
			for i := in.head + 1; i <= 3; i++ {
				batch := v3File(t, fixture, fmt.Sprint("batch", i))
				applyV3Batch(t, codecs, batch, state.Apply, gent.ApplyApplied)
				applyV3Batch(t, codecs, batch, view.Apply, gent.ApplyApplied)
			}
			runner := executor.NewRunner(react.NewWithOutput(tt.NewMockModel(), output.NewImageOutput()),
				&gent.Config{AttachmentStore: files, Codecs: codecs})
			loaded, err := runner.Restore(ctx, state)
			require.NoError(t, err)
			require.Equal(t, gent.RestoreReady, loaded.Status, loaded.Detail)
			defer loaded.Context.Release()
			saved, err := loaded.Context.Task()
			require.NoError(t, err)
			assert.Equal(t, task, saved)
			var native []*gent.ProviderContinuation
			for _, event := range view.Activity {
				if call, ok := event.Payload.(*gent.AfterModelCallEvent); ok {
					native = append(native, call.Response.Choices[0].Continuation)
				}
			}
			require.Len(t, native, 1)
			assert.Empty(t, files.Reads())
			// Neither the typed answer nor the native response needs the PDF.
			require.NoError(t, files.Put(ctx, imageRef, bytes.NewReader(image)))
			value, result, err := runner.GetLastTurnResult(loaded.Context)
			require.NoError(t, err)
			assert.Equal(t, []gent.BinaryContent{{MIMEType: "image/png", Data: image}}, value)
			assert.Equal(t, []gent.ContentPart{imageRef}, result.Output)
			got, err := native[0].ReadItems(ctx, files)
			require.NoError(t, err)
			assert.Equal(t, []json.RawMessage{v3File(t, fixture, "native.json")}, got)
			key := [2]string{run, imageRef.Id}
			assert.Equal(t, [][2]string{key, key}, files.Reads())
		})
	}
}

// Load original receipts from both toolchains, apply a new tail to an old archive, and run
// the saved task. Each path gets its own state because successful Restore transfers ownership.
func TestFixedRunReceiptsAndContinuation(t *testing.T) {
	type input struct{ name string }
	type expected struct{ digest string }
	type testCase struct {
		input    input
		expected expected
	}
	for _, test := range []testCase{
		{input{"v3-go124.zip"},
			expected{"ca1e0c88fa9551b9d07941c307bdf5eed744a3da40825f1563d7a065b6cff3ff"}},
		{input{"v3-go127.zip"},
			expected{"18b4fe4061abfa9aa63c626208101761c838c551e656bf6078351df92e560ba2"}},
		{input{"v4.zip"},
			expected{"ff0fa9cfd4584eb8e0879c326c3cd2b76dab689ad5aab4d74ff9ad22d76e95d8"}},
	} {
		t.Run(test.input.name, func(t *testing.T) {
			data, err := os.ReadFile("testdata/storage/" + test.input.name)
			require.NoError(t, err)
			assert.Equal(t, test.expected.digest, fmt.Sprintf("%x", sha256.Sum256(data)))
			archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
			require.NoError(t, err)
			id := string(v3File(t, archive, "run"))
			codecs := gent.NewCodecRegistry()
			for start := 0; start <= 3; start++ {
				for head := max(2, start); head <= 3; head++ {
					state, view := gent.NewRunState(id), gent.NewRunView(id)
					if start > 0 {
						state = v3State(t, codecs, v3File(t, archive, fmt.Sprint("state", start)))
						require.NoError(t, codecs.Unmarshal(v3File(t, archive, fmt.Sprint("view", start)), view))
					}
					for j := start + 1; j <= head; j++ {
						data := v3File(t, archive, fmt.Sprint("batch", j))
						applyV3Batch(t, codecs, data, state.Apply, gent.ApplyApplied)
						applyV3Batch(t, codecs, data, view.Apply, gent.ApplyApplied)
						applyV3Batch(t, codecs, data, view.Apply, gent.ApplyDuplicate)
					}
					latest := v3State(t, codecs, v3File(t, archive, fmt.Sprint("state", head)))
					assert.Equal(t, latest, state)
					recorder := &memoryRecorder{codecs: codecs}
					model := tt.NewMockModel().AddResponse("New answer.", 3, 2)
					runner := executor.NewRunner(react.NewAgent(model),
						&gent.Config{Codecs: codecs, Recorder: recorder})
					handle, err := runner.Restore(context.Background(), state)
					require.NoError(t, err)
					require.Equal(t, gent.RestoreReady, handle.Status, handle.Detail)
					task, err := handle.Context.Task()
					require.NoError(t, err)
					assert.Equal(t, []json.RawMessage{json.RawMessage(` { "text": "\u0041" } `)},
						task.Messages[0].Continuation.Items)
					var value string
					var result *gent.ExecutionResult
					if head == 3 {
						value, _, err = runner.GetLastTurnResult(handle.Context)
						require.NoError(t, err)
						assert.Equal(t, "Accepted.", value)
						value, result, err = runner.NewTurn(handle.Context, gent.NewTask(gent.TextPart("Next.")))
					} else {
						value, result, err = runner.Continue(handle.Context)
					}
					handle.Context.Release()
					require.NoError(t, err)
					require.Equal(t, gent.ExecutionFinished, result.Status)
					assert.Equal(t, "New answer.", value)
					for _, next := range recorder.batches {
						applyV3Batch(t, codecs, next, view.Apply, gent.ApplyApplied)
					}
					got, err := codecs.Marshal(view)
					require.NoError(t, err)
					var reload gent.RunView
					require.NoError(t, codecs.Unmarshal(got, &reload))
					assert.Equal(t, view.History, reload.History)
				}
			}
		})
	}
}
