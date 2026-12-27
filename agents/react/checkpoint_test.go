package react

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/rickchristie/gent/output"
	"github.com/rickchristie/gent/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCodecsReadInterruptedDynamicRun(t *testing.T) {
	type lookup struct {
		Id int `json:"id"`
	}
	var recovered []*lookup
	spec := gent.DefineToolSpec[*lookup]("lookup").InputCodec("orders.lookup", 1).
		Recovery(func(_ context.Context, request *gent.ToolRecoveryRequest[*lookup]) (
			*gent.ToolRecoveryResponse, error,
		) {
			recovered = append(recovered, request.Input())
			return &gent.ToolRecoveryResponse{Status: gent.ToolRecoveryCompleted,
				Execution: &gent.ToolExecutionResponse{Status: gent.ToolExecuted,
					Parts: []gent.ContentPart{gent.TextPart("Found.")}}}, nil
		}).MustBuild()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	chain := toolchain.New().RegisterTool(spec.Bind(func(context.Context, gent.LoopData, *lookup) (
		*gent.ToolExecutionResponse, error,
	) {
		calls++
		cancel()
		return nil, context.Canceled
	}))
	model := newMockModel(nativeTestResponse(&gent.ContentChoice{
		Completion: gent.ModelCompletion{Status: gent.ModelStatusToolCalls},
		Parts:      []gent.ContentPart{nativeTestCall("call", "lookup", `{"id":7}`)},
	}))
	schema := json.RawMessage(`{"type":"object","properties":{"id":{"type":"integer"}}}`)
	processor, err := output.NewDynamicOutput(schema)
	require.NoError(t, err)
	store := &testRecorder{codecs: gent.NewCodecRegistry()}
	runner := executor.NewRunner(NewLoop(gent.DefaultModelId, processor), &gent.Config{
		Runtime: tt.Runtime(model), ToolChain: chain, Recorder: store, Codecs: store.codecs,
	})
	task := gent.NewTask(gent.TextPart("Find order 7."))
	value, result, err := runner.Run(ctx, "lookup", task)
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, result)
	require.Nil(t, value)
	require.Equal(t, gent.PhaseToolReady, store.view.Checkpoint.Phase)
	snapshot, err := store.codecs.MarshalRunState(store.state)
	require.NoError(t, err)

	// Read and open the saved frame before a worker can register anything on this registry.
	reader, err := gent.NewConfiguredCodecRegistry(Codecs(), spec)
	require.NoError(t, err)
	view := gent.NewRunView(store.view.RunId)
	for _, batch := range store.batches {
		document, err := store.codecs.Marshal(batch)
		require.NoError(t, err)
		receipt := batch.Receipt()
		applied, err := view.ApplyStoredBatch(document, &receipt, reader)
		require.NoError(t, err)
		require.Equal(t, &gent.ApplyStateResult{Status: gent.ApplyApplied}, applied)
	}
	frame := view.Checkpoint.Contexts[0].State["gent:react_frame"]
	// Batch replay can carry the encoded frame without opening it. Check its original wire name.
	missing, err := gent.NewCodecRegistry().Decode(frame)
	assert.Nil(t, missing)
	assert.EqualError(t, err,
		`gent: unknown codec "github.com/rickchristie/gent/agents/react/iterationFrame"`)
	want, err := store.codecs.Decode(frame)
	require.NoError(t, err)
	require.IsType(t, &iterationFrame{}, want)
	got, err := reader.Decode(frame)
	require.NoError(t, err)
	assert.Equal(t, want, got)
	expected, err := store.codecs.MarshalRunViewDisplay(store.view)
	require.NoError(t, err)
	display, err := reader.MarshalRunViewDisplay(view)
	require.NoError(t, err)
	assert.Equal(t, expected, display)
	loaded, err := reader.UnmarshalRunState(snapshot)
	require.NoError(t, err)
	require.Equal(t, gent.RunStateReady, loaded.Status, loaded.Detail)
	assert.Empty(t, recovered)

	// A worker can reuse this registry. Its normal setup repeats the checkpoint registration.
	const answer = `{"id":7}`
	next := newMockModel(nativeTestResponse(answerChoice(answer)))
	worker := executor.NewRunner(NewLoop(gent.DefaultModelId, processor), &gent.Config{
		Runtime: tt.Runtime(next), ToolChain: chain, Codecs: reader,
	})
	value, result, err = worker.Resume(t.Context(), loaded.State)
	require.NoError(t, err)
	assert.Equal(t, json.RawMessage(answer), value)
	assert.Equal(t, &gent.ExecutionResult{
		Status: gent.ExecutionFinished, TurnId: view.Checkpoint.Contexts[0].TurnId,
		TerminationReason: gent.TerminationSuccess, Output: []gent.ContentPart{gent.TextPart(answer)},
	}, result)
	assert.Equal(t, []*lookup{{Id: 7}}, recovered)
	assert.Equal(t, 1, calls)
	assert.Equal(t, 1, model.callCount)
	assert.Equal(t, 1, next.callCount)
}

func TestCodecsKeepApplicationTypesSeparate(t *testing.T) {
	type decision struct{ Approved bool }
	type query struct{ Id int }
	processor, err := output.NewJsonOutput[decision]()
	require.NoError(t, err)
	agent := NewLoop(gent.DefaultModelId, processor)
	spec := gent.DefineToolSpec[query]("lookup").InputCodec("orders.lookup", 1).MustBuild()
	writer, err := gent.NewConfiguredCodecRegistry(agent, spec)
	require.NoError(t, err)
	type input struct {
		value    any
		provider gent.CodecProvider
	}
	type expected struct{ message string }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, test := range []testCase{
		{"output", input{decision{true}, agent},
			expected{`gent: unknown codec "github.com/rickchristie/gent/agents/react/decision"`}},
		{"tool input", input{query{7}, spec}, expected{`gent: unknown codec "orders.lookup"`}},
	} {
		t.Run(test.name, func(t *testing.T) {
			encoded, err := writer.Encode(test.input.value)
			require.NoError(t, err)
			reader, err := gent.NewConfiguredCodecRegistry(Codecs())
			require.NoError(t, err)
			got, err := reader.Decode(encoded)
			assert.Nil(t, got)
			assert.EqualError(t, err, test.expected.message)
			require.NoError(t, test.input.provider.RegisterCodecs(reader))
			got, err = reader.Decode(encoded)
			require.NoError(t, err)
			assert.Equal(t, test.input.value, got)
		})
	}
}
