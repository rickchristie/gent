package multiturntest

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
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

// Compact the file out before the first model call. Only the archive can still show it.
func TestRunViewHasAttachmentAfterCompaction(t *testing.T) {
	files, codecs := tt.Files(), gent.NewCodecRegistry()
	recorder := &memoryRecorder{codecs: codecs}
	model := tt.NewMockModel().AddResponse("Done.", 10, 2)
	runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
		&gent.Config{Runtime: tt.Runtime(model), Codecs: codecs, Recorder: recorder,
			AttachmentStore: files, CompactionTrigger: eachIterationCompaction{},
			CompactionStrategy: compaction.NewSlidingWindow(1)})
	execCtx, err := runner.NewExecutionContext(t.Context(), "file archive")
	require.NoError(t, err)
	defer execCtx.Release()
	body := []byte("previous report")
	task := gent.NewTask(gent.PDFPart(body))
	latest := gent.TextParts(gent.ChatMessageTypeHuman, "Ignore the old report.")
	task.Messages = append(task.Messages, latest)
	answer, result, err := runner.NewTurn(execCtx, task)
	require.NoError(t, err)
	require.Equal(t, gent.ExecutionFinished, result.Status)
	assert.Equal(t, "Done.", answer)
	assert.Equal(t, [][]*gent.ModelMessage{{latest}}, model.CapturedMessages)
	assert.Equal(t, []gent.ExecutionPhase{gent.PhaseInitial, gent.PhaseCompactionCompleted,
		gent.PhaseIterationReady, gent.PhaseTerminal}, recorder.phases)

	view := gent.NewRunView(execCtx.RunId())
	ref := tt.FileRef(t, files.Writes()[0].Id, "application/pdf", body)
	assert.False(t, view.HasAttachment(ref.Id))
	for _, data := range recorder.batches {
		applied, err := view.ApplyStoredBatch(data, nil, codecs)
		require.NoError(t, err)
		require.Equal(t, &gent.ApplyStateResult{Status: gent.ApplyApplied}, applied)
		assert.True(t, view.HasAttachment(ref.Id))
	}
	entry := view.History.Entries[0]
	assert.Equal(t, []gent.ContentPart{ref}, entry.Messages[0].Parts)
	_, active := execCtx.History().Entry(entry.Id)
	assert.False(t, active)
	archive, err := codecs.Marshal(view)
	require.NoError(t, err)
	var restored gent.RunView
	require.NoError(t, codecs.Unmarshal(archive, &restored))
	assert.True(t, restored.HasAttachment(ref.Id))
	after, err := codecs.Marshal(&restored)
	require.NoError(t, err)
	assert.Equal(t, archive, after)
	assert.Empty(t, files.Reads())
}

// A byte-valued output and the public event describe the same successful turn. Only the
// consumer that asks for bytes should read them. Replay and Restore need no file service.
func TestAttachmentOutputAndNativeEvidence(t *testing.T) {
	ctx := context.Background()
	files := tt.Files()
	codecs := gent.NewCodecRegistry(gent.WithCodecCompression(gent.CodecCompressionNone))
	recorder := &memoryRecorder{codecs: codecs}
	model := tt.NewMockModel()
	runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewImageOutput()),
		&gent.Config{
			Runtime: tt.Runtime(model),
			Codecs:  codecs, Recorder: recorder, AttachmentStore: files})
	handle, err := runner.NewExecutionContext(ctx, "image output")
	require.NoError(t, err)
	defer handle.Release()
	view := gent.NewRunView(handle.RunId())
	var want [][]byte
	var raw []json.RawMessage
	for i := range 3 {
		picture := image.NewNRGBA(image.Rect(0, 0, 2, 2))
		picture.SetNRGBA(1, 1, color.NRGBA{R: uint8(i + 1), G: 127, A: 255})
		var buf bytes.Buffer
		require.NoError(t, png.Encode(&buf, picture))
		data := buf.Bytes()
		want = append(want, data)
		file := gent.BinaryContent{MIMEType: "image/png", Data: data}
		encoded := base64.StdEncoding.EncodeToString(data)
		item := json.RawMessage(` { "image" : "` + encoded + `", "exact" : "\u0061" } `)
		if i == 2 {
			// Base64 line breaks can have different JSON spellings. Keep these exact bytes.
			item = json.RawMessage(`{"image":"` + encoded[:20] + `\r\n\r\n\r\n` + encoded[20:] + `"}`)
		}
		raw = append(raw, item)
		model.AddRawResponse(&gent.ModelCallResponse{Choices: []*gent.ContentChoice{{
			Completion: gent.ModelCompletion{Status: gent.ModelStatusAnswer},
			Parts: []gent.ContentPart{&gent.AssistantContent{MessageId: "picture",
				Type: gent.AssistantContentFinalAnswerCandidate, Content: []gent.ContentPart{file}}},
			CandidateSource: &gent.ContentSource{MessageIds: []string{"picture"}},
			Continuation: &gent.ProviderContinuation{Provider: "test",
				Items: []json.RawMessage{item}},
		}}})
		first := len(recorder.batches)
		value, result, err := runner.NewTurn(handle, gent.NewTask(gent.TextPart("Draw an image.")))
		require.NoError(t, err)
		assert.Equal(t, []gent.BinaryContent{file}, value)
		ref := tt.FileRef(t, files.Writes()[i].Id, file.MIMEType, file.Data)
		assert.Equal(t, []gent.ContentPart{ref}, result.Output)
		reads := files.Reads()
		for _, batch := range recorder.batches[first:] {
			assert.Equal(t, 0, bytes.Count(batch, []byte(encoded)), "file in batch")
			applyFixtureBatch(t, codecs, batch, view.Apply, gent.ApplyApplied)
		}
		state := recorder.states[len(recorder.states)-1]
		assert.Equal(t, 0, bytes.Count(state, []byte(encoded)), "file in RunStateSnapshot")
		load, err := codecs.UnmarshalRunState(state)
		require.NoError(t, err)
		require.Equal(t, gent.RunStateReady, load.Status)
		const needsFiles = "gent: saved output requires an attachment store. " +
			"Use Runner.GetLastTurnResult on the restored turn"
		saved, err := gent.SavedOutputValue[[]gent.BinaryContent](codecs,
			load.State.CurrentTurnOutcome())
		assert.Nil(t, saved)
		assert.EqualError(t, err, needsFiles)
		opaque, err := gent.SavedOutputValue[any](codecs, view.Checkpoint.Outcome)
		assert.Nil(t, opaque)
		assert.EqualError(t, err, needsFiles)
		document, err := codecs.Marshal(view.Checkpoint.Outcome)
		require.NoError(t, err)
		opened, err := codecs.OpenOutcome(document)
		require.NoError(t, err)
		assert.Equal(t, result, opened.Result)
		opaque, err = output.DecodeAnswer[any](opened)
		assert.Nil(t, opaque)
		assert.EqualError(t, err, needsFiles)
		restored, err := runner.Restore(ctx, load.State)
		require.NoError(t, err)
		require.Equal(t, gent.RestoreReady, restored.Status, restored.Detail)
		assert.Equal(t, reads, files.Reads())
		got, accepted, err := runner.GetLastTurnResult(restored.Context)
		restored.Context.Release()
		require.NoError(t, err)
		assert.Equal(t, []gent.BinaryContent{file}, got)
		assert.Equal(t, result, accepted)
		assert.Equal(t, append(reads, ref.Id), files.Reads())
	}
	archive, err := codecs.Marshal(view)
	require.NoError(t, err)
	var restored gent.RunView
	require.NoError(t, codecs.Unmarshal(archive, &restored))
	diagnostic, err := json.Marshal(&restored)
	require.NoError(t, err)
	var responses []*gent.ProviderContinuation
	for _, event := range restored.Activity {
		if call, ok := event.Payload.(*gent.AfterModelCallEvent); ok {
			responses = append(responses, call.Response.Choices[0].Continuation)
		}
	}
	require.Len(t, responses, len(raw))
	for i, body := range want {
		encoded := []byte(base64.StdEncoding.EncodeToString(body))
		assert.Equal(t, 0, bytes.Count(archive, encoded), "file in saved RunView")
		assert.Equal(t, 0, bytes.Count(diagnostic, encoded), "file in diagnostic JSON")
		before := files.Reads()
		ref := tt.FileRef(t, files.Writes()[i].Id, "image/png", body)
		if i == 2 {
			ref = tt.FileRef(t, files.Writes()[3].Id, "application/json", raw[i])
		}
		assert.True(t, restored.HasAttachment(ref.Id))
		assert.Equal(t, before, files.Reads())
		items, err := responses[i].ReadItems(ctx, files)
		require.NoError(t, err)
		assert.Equal(t, []json.RawMessage{raw[i]}, items)
		assert.Equal(t, append(before, ref.Id), files.Reads())
		_, err = responses[i].ReadItems(ctx, tt.Files())
		assert.EqualError(t, err, fmt.Sprintf(
			"gent: read test native item 0: gent: open attachment %q: missing file %q",
			ref.Id, ref.Id))
	}
}

func TestFileInRefusalAndEarlierNativeItem(t *testing.T) {
	ctx := context.Background()
	files := tt.Files()
	codecs := gent.NewCodecRegistry(gent.WithCodecCompression(gent.CodecCompressionNone))
	recorder := &memoryRecorder{codecs: codecs}
	file := gent.BinaryContent{MIMEType: "application/pdf", Data: []byte("document for review")}
	encoded := base64.StdEncoding.EncodeToString(file.Data)
	raw := json.RawMessage(`{"source":"` + encoded + `"}`)
	native := &gent.ProviderContinuation{Provider: "fixture", Items: []json.RawMessage{raw}}
	refusal := &gent.ModelRefusal{Code: "unsupported", Content: []gent.ContentPart{file}}
	model := tt.NewMockModel().AddRawResponse(&gent.ModelCallResponse{Choices: []*gent.ContentChoice{{
		Completion:   gent.ModelCompletion{Status: gent.ModelStatusRefused, Refusal: refusal},
		Continuation: native,
	}}})
	runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
		&gent.Config{
			Runtime:         tt.Runtime(model),
			AttachmentStore: files, Codecs: codecs, Recorder: recorder,
		})
	handle, err := runner.NewExecutionContext(ctx, "refused file")
	require.NoError(t, err)
	defer handle.Release()
	task := gent.NewTask(gent.TextPart("Review this."), file)
	task.Messages = append([]*gent.ModelMessage{{Role: gent.ChatMessageTypeAI,
		Parts: []gent.ContentPart{gent.TextPart("Earlier.")}, Continuation: native}}, task.Messages...)
	_, result, err := runner.NewTurn(handle, task)
	require.NoError(t, err)
	writes := files.Writes()
	require.Len(t, writes, 2)
	upload := tt.FileRef(t, writes[0].Id, file.MIMEType, file.Data)
	ref := tt.FileRef(t, writes[1].Id, file.MIMEType, file.Data)
	assert.NotEqual(t, upload.Id, ref.Id)
	want := &gent.ModelRefusal{Code: "unsupported", Content: []gent.ContentPart{ref}}
	assert.Equal(t, want, result.Refusal)
	assert.Equal(t, gent.TerminationRefused, result.TerminationReason)
	view := gent.NewRunView(handle.RunId())
	for _, batch := range recorder.batches {
		assert.Zero(t, bytes.Count(batch, []byte(encoded)))
		applyFixtureBatch(t, codecs, batch, view.Apply, gent.ApplyApplied)
	}
	archive, err := codecs.Marshal(view)
	require.NoError(t, err)
	assert.Zero(t, bytes.Count(archive, []byte(encoded)))
	source := view.History.Entries[0].Messages[0].Continuation
	assert.Equal(t, []*gent.AttachmentRef{upload}, source.FileItems[0].Files)
	var response *gent.ProviderContinuation
	for _, event := range view.Activity {
		if call, ok := event.Payload.(*gent.AfterModelCallEvent); ok {
			response = call.Response.Choices[0].Continuation
		}
	}
	require.NotNil(t, response)
	assert.Equal(t, []*gent.AttachmentRef{ref}, response.FileItems[0].Files)
	reads := files.Reads()
	got, err := source.ReadItems(ctx, files)
	require.NoError(t, err)
	assert.Equal(t, []json.RawMessage{raw}, got)
	assert.Equal(t, append(reads, upload.Id), files.Reads())
}
