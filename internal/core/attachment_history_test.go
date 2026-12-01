package gent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHistoryUpdateCollectsFilesAcrossAllAppendedEntries(t *testing.T) {
	type input struct{ separateEntries bool }
	type expected struct{ messageCounts []int }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, test := range []testCase{
		{"later message", input{}, expected{[]int{2}}},
		{"later entry", input{true}, expected{[]int{1, 1}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			files, codecs := testFiles(), NewCodecRegistry(WithCodecCompression(CodecCompressionNone))
			save := &runStateRecorder{codecs: codecs, capture: true}
			file := BinaryContent{MIMEType: "application/pdf", Data: []byte("first edition of the file")}
			body := base64.StdEncoding.EncodeToString(file.Data)
			const prefix, suffix = ` { "document" : "`, `", "page":1 } `
			item := json.RawMessage(prefix + body + suffix)
			native := &ProviderContinuation{Provider: "fixture",
				Items: []json.RawMessage{json.RawMessage(`{"kind":"note"}`), item}}
			first := &MessageContent{Role: ChatMessageTypeAI, Continuation: native,
				Parts: []ContentPart{TextPart("Original evidence.")}}
			first.SetMetadata("source", "original")
			last := &MessageContent{Role: ChatMessageTypeHuman, Parts: []ContentPart{file}}
			entries := [][]*MessageContent{{first, last}}
			if test.input.separateEntries {
				entries = [][]*MessageContent{{first}, {last}}
			}
			loop := &turnTestLoop{next: func(execCtx *ExecutionContext) (*AgentLoopResult, error) {
				draft := execCtx.ContextDraft()
				update := HistoryUpdate{ExpectedDraftRevision: draft.Revision,
					Active: draft.Active, Reason: ContextAppend}
				for _, messages := range entries {
					entry, err := execCtx.NewHistoryEntry(&HistoryEntry{Messages: messages})
					if err != nil {
						return nil, err
					}
					update.AppendedEntries = append(update.AppendedEntries, entry)
					update.Active = append(update.Active, entry.Id)
				}
				if err := execCtx.UpdateHistory(update); err != nil {
					return nil, err
				}
				return acceptTurnText(execCtx, "Saved.")
			}}
			runner := NewRunner[string](loop, &Config{
				Codecs: codecs, Recorder: save, AttachmentStore: files,
			})
			execCtx, err := runner.NewExecutionContext(ctx, t.Name())
			require.NoError(t, err)
			defer execCtx.Release()
			answer, result, err := runner.NewTurn(execCtx, NewTask(TextPart("Record the file.")))
			require.NoError(t, err)
			assert.Equal(t, "Saved.", answer)
			require.Equal(t, ExecutionFinished, result.Status)
			view := NewRunView(execCtx.RunId())
			for _, data := range save.batches {
				var batch SaveBatch
				require.NoError(t, codecs.Unmarshal(data, &batch))
				applied, err := view.Apply(&batch, codecs)
				require.NoError(t, err)
				require.Equal(t, &ApplyStateResult{Status: ApplyApplied}, applied)
			}
			archive, err := codecs.Marshal(view)
			require.NoError(t, err)
			var restored RunView
			require.NoError(t, codecs.Unmarshal(archive, &restored))
			diagnostic, err := json.Marshal(&restored)
			require.NoError(t, err)
			assert.Equal(t, 0, bytes.Count(diagnostic, []byte(body)))

			ref := expectedFile(execCtx.RunId(), file.MIMEType, file.Data)
			stored := &ProviderContinuation{Provider: native.Provider,
				Items: []json.RawMessage{native.Items[0], nil}, FileItems: map[int]*NativeFileItem{
					1: {Fragments: [][]byte{[]byte(prefix), []byte(suffix)}, Files: []*AttachmentRef{ref}},
				}}
			var messages []*MessageContent
			for i, count := range test.expected.messageCounts {
				entry := restored.History.Entries[1+i]
				require.Len(t, entry.Messages, count)
				messages = append(messages, entry.Messages...)
			}
			assert.Equal(t, []*MessageContent{
				{Role: first.Role, Parts: first.Parts, Metadata: first.Metadata, Continuation: stored},
				{Role: last.Role, Parts: []ContentPart{ref}},
			}, messages)
			assert.Equal(t, []ContentPart{file}, last.Parts)
			assert.Equal(t, item, first.Continuation.Items[1])
			assert.Empty(t, files.Reads())
			items, err := messages[0].Continuation.ReadItems(ctx, files)
			require.NoError(t, err)
			assert.Equal(t, native.Items, items)
			assert.Equal(t, [][2]string{{ref.RunId, ref.Id}}, files.Reads())
		})
	}
}
