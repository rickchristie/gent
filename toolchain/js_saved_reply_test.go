package toolchain

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type programReplyStore struct {
	*toolTestRecorder
	accepted     *gent.ToolCallRecord
	first, outer []byte
	end          int
	failure      error
}

func (store *programReplyStore) Save(ctx context.Context, batch *gent.SaveBatch,
	capture func() (*gent.RunState, error),
) error {
	if err := store.toolTestRecorder.Save(ctx, batch, capture); err != nil {
		return err
	}
	if len(store.batches) == 1 {
		store.first = store.runStateSnapshot
	}
	for _, event := range batch.Events {
		finished, ok := event.Payload.(*gent.AfterToolCallEvent)
		if !ok || finished.ToolName != nativeCodeTool {
			continue
		}
		store.accepted = finished.Output.(*gent.ToolCallRecord)
		store.outer = store.runStateSnapshot
		store.end = len(store.batches)
		// The after-tool save accepts the reply, plan cursor, and cleared program together.
		// Storage can commit it even when its acknowledgment does not reach the worker.
		return store.failure
	}
	return nil
}

func TestProgramReusesAcceptedOuterReply(t *testing.T) {
	type input struct {
		saveError error
		wrap      func(string) string
	}
	type expected struct {
		calls, recoveries int
		output            string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	cases := []testCase{
		{"after tool before iteration completion", input{}, expected{1, 0, `<output>
computed value
</output>`}},
		{"lost acknowledgment", input{errors.New("outer reply acknowledgment lost"),
			func(s string) string { return "Script result: " + s }},
			expected{1, 0, "Script result: computed value"}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			calls, recoveries := 0, 0
			data, err := gent.DataPart(map[string]any{"order": "O1"})
			require.NoError(t, err)
			build := func() *JsToolChainWrapper {
				tool := gent.DefineTool("fetch", func(context.Context, gent.LoopData, struct{}) (
					*gent.ToolExecutionResponse, error,
				) {
					calls++
					return &gent.ToolExecutionResponse{Status: gent.ToolExecuted,
						Parts:        []gent.ContentPart{data, gent.PDFPart([]byte("%PDF-test"))},
						Instructions: "Check the receipt."}, nil
				}).Recovery(func(context.Context, *gent.ToolRecoveryRequest[struct{}]) (
					*gent.ToolRecoveryResponse, error,
				) {
					recoveries++
					return &gent.ToolRecoveryResponse{Status: gent.ToolRecoveryUnresolved}, nil
				}).MustBuild()
				return NewJsToolChainWrapper(New().RegisterTool(tool))
			}
			chain := build()
			if test.input.wrap != nil {
				chain.WithCodeOutputWrapper(test.input.wrap)
			}
			codecs := gent.NewCodecRegistry()
			store := &programReplyStore{toolTestRecorder: &toolTestRecorder{codecs: codecs, capture: true},
				failure: test.input.saveError}
			raw, err := json.Marshal(codeInput{Code: `const reply=tool.call({tool:"fetch",args:{}});
tool.forward(reply.parts.filter(p=>p.kind==="bytes")); console.log("computed value");`})
			require.NoError(t, err)
			var plan *gent.ToolPlan
			loop := planTestLoop(chain,
				[]*gent.ModelToolCallRequest{nativeCall(nativeCodeTool, string(raw))}, &plan)
			files := tt.Files()
			runner := executor.NewRunner[string](loop, &gent.Config{Codecs: codecs,
				Recorder: store, ToolChain: chain, AttachmentStore: files})
			execCtx, err := runner.NewExecutionContext(context.Background(), "program")
			require.NoError(t, err)
			defer execCtx.Release()
			_, _, err = runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Fetch and display the PDF.")))
			assert.ErrorIs(t, err, test.input.saveError)
			require.NotNil(t, store.accepted)
			assert.Equal(t, []gent.ContentPart{
				gent.TextPart("Tool fetch (call " + execCtx.ContextId() + ":tool:2):"),
				data,
				tt.FileRef(t, files.Writes()[0].Id, "application/pdf", []byte("%PDF-test")),
				gent.TextPart("Check the receipt."),
				gent.TextPart(test.expected.output),
			}, store.accepted.Response().Parts())
			require.Greater(t, store.end, 1)
			view := gent.NewRunView(execCtx.RunId())
			for _, doc := range store.batches[:store.end] {
				var batch gent.SaveBatch
				require.NoError(t, codecs.Unmarshal(doc, &batch))
				applied, err := view.Apply(&batch, codecs)
				require.NoError(t, err)
				require.Equal(t, gent.ApplyApplied, applied.Status)
			}
			var archived []*gent.ToolCallRecord
			for _, event := range view.Activity {
				after, ok := event.Payload.(*gent.AfterToolCallEvent)
				if ok && after.ToolName == nativeCodeTool {
					archived = append(archived, after.Output.(*gent.ToolCallRecord))
				}
			}
			assert.Equal(t, []*gent.ToolCallRecord{store.accepted}, archived)
			_, err = codecs.MarshalRunViewDisplay(view)
			require.NoError(t, err)
			// A fresh chain and registry must reuse the accepted outer reply. In particular,
			// rebuilding recovery output must not lose console output or forwarded bytes.
			for _, start := range []int{0, 1, store.end} {
				freshChain := build().WithCodeOutputWrapper(func(string) string {
					t.Error("the accepted script output was rendered again")
					return "Replacement"
				})
				freshCodecs, err := gent.NewConfiguredCodecRegistry(freshChain)
				require.NoError(t, err)
				state := store.replay(t, execCtx.RunId(), freshCodecs, start)
				freshStore := &toolTestRecorder{codecs: freshCodecs, capture: true}
				var resumed *gent.ToolPlan
				freshLoop := planTestLoop(freshChain, nil, &resumed)
				freshRunner := executor.NewRunner[string](freshLoop, &gent.Config{
					Codecs: freshCodecs, Recorder: freshStore, ToolChain: freshChain, AttachmentStore: files,
				})
				restored, err := freshRunner.Restore(t.Context(), state)
				require.NoError(t, err)
				require.Equal(t, gent.RestoreReady, restored.Status)
				fresh := restored.Context
				t.Cleanup(fresh.Release)
				_, found, err := fresh.CheckpointState("gent:program")
				require.NoError(t, err)
				require.False(t, found)
				_, completed, err := freshRunner.Continue(fresh)
				require.NoError(t, err)
				require.Equal(t, gent.ExecutionFinished, completed.Status)
				assert.Equal(t, test.expected.calls, calls)
				assert.Equal(t, test.expected.recoveries, recoveries)
				assert.Equal(t, []*gent.ToolCallRecord{store.accepted}, resumed.Results)
				assertProgramStateCleared(t, fresh)
				var toolEvents []string
				for _, data := range freshStore.batches {
					var batch gent.SaveBatch
					require.NoError(t, freshCodecs.Unmarshal(data, &batch))
					if len(store.batches) == 1 {
						store.first = store.runStateSnapshot
					}
					for _, event := range batch.Events {
						if event.ToolCallId != "" {
							toolEvents = append(toolEvents, event.Type)
						}
					}
				}
				assert.Nil(t, toolEvents)
			}
		})
	}
}

func (store *programReplyStore) replay(t *testing.T, runId string, codecs *gent.CodecRegistry,
	start int,
) *gent.RunState {
	t.Helper()
	state := gent.NewRunState(runId)
	if start > 0 {
		doc := store.first
		if start == store.end {
			doc = store.outer
		}
		loaded, err := codecs.UnmarshalRunState(doc)
		require.NoError(t, err)
		require.Equal(t, gent.RunStateReady, loaded.Status)
		state = loaded.State
	}
	for _, doc := range store.batches[start:store.end] {
		var batch gent.SaveBatch
		require.NoError(t, codecs.Unmarshal(doc, &batch))
		applied, err := state.Apply(&batch, codecs)
		require.NoError(t, err)
		require.Equal(t, gent.ApplyApplied, applied.Status)
	}
	return state
}
