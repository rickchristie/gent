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

// Keep the source run fixed. Generating new identities or timestamps changes both the JSON
// size and the compression result, even when the same twelve turns complete.
func BenchmarkRunViewDisplay(b *testing.B) {
	wire, err := os.ReadFile("testdata/storage/v4-display-12.json")
	require.NoError(b, err)
	require.Equal(b, "938d11275296aa44c1d3c1df3ff82496c8e161977099f69be5f18b168b8cae0b",
		fmt.Sprintf("%x", sha256.Sum256(wire)))
	codecs := gent.NewCodecRegistry()
	var view gent.RunView
	require.NoError(b, codecs.Unmarshal(wire, &view))
	b.Run("OrdinaryJSON", func(b *testing.B) {
		benchmarkDisplay(b, func() ([]byte, error) { return json.Marshal(&view) })
	})
	b.Run("DisplayV1", func(b *testing.B) {
		benchmarkDisplay(b, func() ([]byte, error) { return codecs.MarshalRunViewDisplay(&view) })
	})
}

func benchmarkDisplay(b *testing.B, encode func() ([]byte, error)) {
	b.ReportAllocs()
	var wire []byte
	var err error
	for b.Loop() {
		if wire, err = encode(); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(len(wire)), "JSON-B/op")
}

// The Recorder sees an expanded task. A reader of its isolated tail sees the same receipt
// with references to earlier text. Copying both together must preserve each representation.
func TestCloneKeepsLiveAndDetachedFormsOfOneBatch(t *testing.T) {
	codecs := gent.NewCodecRegistry(gent.WithCodecLimits(gent.CodecLimits{MaxEncodedBytes: 1 << 20}))
	var live *gent.SaveBatch
	save := &memoryRecorder{codecs: codecs, afterSave: func(batch *gent.SaveBatch) { live = batch }}
	model := tt.NewMockModel().AddResponse("Reviewed.", 10, 2)
	runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
		&gent.Config{
			Runtime: tt.Runtime(model),
			Codecs:  codecs, Recorder: save})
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

// Load a queued upload without an execution context. The original task is a stable input
// for both the dispatcher and the mixed v4 layout check below.
func fixedUpload(t *testing.T) *gent.Task {
	t.Helper()
	data, err := os.ReadFile("testdata/storage/v4-global-task.json")
	require.NoError(t, err)
	require.Equal(t, "2d28f02c26dded623c1b081c202d7b7e605e049c998d5937849ebb45876ae6d0",
		fmt.Sprintf("%x", sha256.Sum256(data)))
	var task *gent.Task
	require.NoError(t, gent.NewCodecRegistry().Unmarshal(data, &task))
	return task
}

func TestFixedGlobalAttachment(t *testing.T) {
	task := fixedUpload(t)
	body := []byte("%PDF-fixture")
	ref := tt.FileRef(t, "e48d3ffc-d0bd-46e6-90f1-3349c5b4cc92", "application/pdf", body)
	require.Equal(t, gent.NewTask(gent.TextPart("Read the PDF."), ref), task)
	ctx, files := t.Context(), tt.Files()
	require.NoError(t, files.Put(ctx, ref, bytes.NewReader(body)))
	model := tt.NewMockModel().AddResponse("Read.", 1, 1)
	runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
		&gent.Config{Runtime: tt.Runtime(model), AttachmentStore: files})
	value, result, err := runner.Run(ctx, "queued upload", task)
	require.NoError(t, err)
	assert.Equal(t, "Read.", value)
	assert.Equal(t, gent.ExecutionFinished, result.Status)
	original := gent.NewTask(gent.TextPart("Read the PDF."), gent.PDFPart(body))
	assert.Equal(t, [][]*gent.ModelMessage{original.Messages}, model.CapturedMessages)
	assert.Equal(t, []gent.AttachmentRef{*ref}, files.Writes())
}

// The fixed v4 archive contains references to two distinct files. Restoring a typed image
// result or reading its native evidence must fetch only the referenced image.
func TestFixedFileReferencesAndNativeEvidence(t *testing.T) {
	const name = "testdata/storage/v4-files.zip"
	const digest = "883f8e3e30cbabe96faa2ec44ebe55c303aeffaa5e666ff483fc7e00d3b93570"
	data, err := os.ReadFile(name)
	require.NoError(t, err)
	require.Equal(t, digest, fmt.Sprintf("%x", sha256.Sum256(data)))
	fixture, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	require.NoError(t, err)
	run := string(fixtureFile(t, fixture, "run"))
	image := fixtureFile(t, fixture, "output.png")
	legacy := func(mime string, data []byte) *gent.AttachmentRef {
		digest := fmt.Sprintf("%x", sha256.Sum256(data))
		return &gent.AttachmentRef{Id: digest, SHA256: digest, MIMEType: mime, SizeBytes: len(data)}
	}
	imageRef := legacy("image/png", image)
	pdf := legacy("application/pdf", fixtureFile(t, fixture, "input.pdf"))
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
				state = fixtureState(t, codecs, fixtureFile(t, fixture, fmt.Sprint("state", in.head)))
				require.NoError(t, codecs.Unmarshal(fixtureFile(t, fixture, fmt.Sprint("view", in.head)), view))
			}
			for i := in.head + 1; i <= 3; i++ {
				batch := fixtureFile(t, fixture, fmt.Sprint("batch", i))
				applyFixtureBatch(t, codecs, batch, state.Apply, gent.ApplyApplied)
				applyFixtureBatch(t, codecs, batch, view.Apply, gent.ApplyApplied)
			}
			runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewImageOutput()),
				&gent.Config{
					Runtime:         tt.Runtime(tt.NewMockModel()),
					AttachmentStore: files, Codecs: codecs})
			loaded, err := runner.Restore(ctx, state)
			require.NoError(t, err)
			require.Equal(t, gent.RestoreReady, loaded.Status, loaded.Detail)
			defer loaded.Context.Release()
			saved, err := loaded.Context.Task()
			require.NoError(t, err)
			// Compare the public metadata. The private namespace remains in the original
			// receipts checked above.
			assertSameJSON := func(want, got any) {
				expected, err := json.Marshal(want)
				require.NoError(t, err)
				actual, err := json.Marshal(got)
				require.NoError(t, err)
				assert.JSONEq(t, string(expected), string(actual))
			}
			assertSameJSON(task, saved)
			assert.True(t, view.HasAttachment(pdf.Id))
			// A subsequent turn can add a UUID to a run with a digest-keyed PDF.
			// The same table must preserve both sets of declarations in either order.
			queued := fixedUpload(t)
			for _, pair := range [][]*gent.Task{{saved, queued}, {queued, saved}} {
				data, err := codecs.Marshal(pair)
				require.NoError(t, err)
				var got []*gent.Task
				require.NoError(t, codecs.Unmarshal(data, &got))
				assert.Equal(t, pair, got)
				clone, err := codecs.Clone(pair)
				require.NoError(t, err)
				assert.Equal(t, pair, clone)
			}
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
			assertSameJSON([]gent.ContentPart{imageRef}, result.Output)
			got, err := native[0].ReadItems(ctx, files)
			require.NoError(t, err)
			assert.Equal(t, []json.RawMessage{fixtureFile(t, fixture, "native.json")}, got)
			assert.Equal(t, []string{imageRef.Id, imageRef.Id}, files.Reads())
		})
	}
}

// Load original receipts from the released v4 writer, apply a new tail to an old archive, and run
// the saved task. Each path gets its own state because successful Restore transfers ownership.
func TestFixedRunReceiptsAndContinuation(t *testing.T) {
	type input struct{ name string }
	type expected struct{ digest string }
	type testCase struct {
		input    input
		expected expected
	}
	for _, test := range []testCase{
		{input{"v4.zip"},
			expected{"ff0fa9cfd4584eb8e0879c326c3cd2b76dab689ad5aab4d74ff9ad22d76e95d8"}},
	} {
		t.Run(test.input.name, func(t *testing.T) {
			data, err := os.ReadFile("testdata/storage/" + test.input.name)
			require.NoError(t, err)
			assert.Equal(t, test.expected.digest, fmt.Sprintf("%x", sha256.Sum256(data)))
			archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
			require.NoError(t, err)
			id := string(fixtureFile(t, archive, "run"))
			codecs := gent.NewCodecRegistry()
			for start := 0; start <= 3; start++ {
				for head := max(2, start); head <= 3; head++ {
					state, view := gent.NewRunState(id), gent.NewRunView(id)
					if start > 0 {
						state = fixtureState(t, codecs, fixtureFile(t, archive, fmt.Sprint("state", start)))
						require.NoError(t, codecs.Unmarshal(fixtureFile(t, archive, fmt.Sprint("view", start)), view))
					}
					for j := start + 1; j <= head; j++ {
						data := fixtureFile(t, archive, fmt.Sprint("batch", j))
						applyFixtureBatch(t, codecs, data, state.Apply, gent.ApplyApplied)
						applyFixtureBatch(t, codecs, data, view.Apply, gent.ApplyApplied)
						applyFixtureBatch(t, codecs, data, view.Apply, gent.ApplyDuplicate)
					}
					latest := fixtureState(t, codecs, fixtureFile(t, archive, fmt.Sprint("state", head)))
					assert.Equal(t, latest, state)
					recorder := &memoryRecorder{codecs: codecs}
					model := tt.NewMockModel().AddResponse("New answer.", 3, 2)
					runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
						&gent.Config{
							Runtime: tt.Runtime(model),
							Codecs:  codecs, Recorder: recorder})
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
						applyFixtureBatch(t, codecs, next, view.Apply, gent.ApplyApplied)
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
