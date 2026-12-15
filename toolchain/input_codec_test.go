package toolchain

import (
	"context"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/executor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These distinct Go types stand for two installations on opposite sides of a package move.
type previousSearch struct {
	Query string `json:"query"`
}

type currentSearch struct {
	Query string `json:"query"`
}

const previousSearchID = "app.example/oldpackage/searchInput"

func interruptedSearch(t *testing.T) (string, *toolTestRecorder, gent.ToolIdentity) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	old := gent.NewCodecRegistry()
	require.NoError(t, old.RegisterType(previousSearchID, 1, previousSearch{}))
	var identity gent.ToolIdentity
	chain := New().RegisterTool(gent.DefineTool("search", func(ctx context.Context,
		input *previousSearch,
	) (*gent.ToolExecutionResponse, error) {
		assert.Equal(t, &previousSearch{"coverage"}, input)
		var ok bool
		identity, ok = gent.ToolIdentityFromContext(ctx)
		assert.True(t, ok)
		cancel()
		return nil, context.Canceled
	}).MustBuild())
	var plan *gent.ToolPlan
	calls := []*gent.ModelToolCallRequest{nativeCall("search", `{"query":"coverage"}`)}
	loop := planTestLoop(chain, calls, &plan)
	run := loop.next
	loop.next = func(execCtx *gent.ExecutionContext) (*gent.AgentLoopResult, error) {
		// The same input in an application event is saved as a concrete value. Both its
		// envelope and the opaque input on the tool event contribute to this batch's digest.
		execCtx.PublishCommonEvent("audit", "Requested search", &previousSearch{"coverage"})
		return run(execCtx)
	}
	runner, execCtx, store := newToolTestRun(t, ctx, loop, &gent.Config{ToolChain: chain, Codecs: old})
	_, result, err := runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Find coverage.")))
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, result)
	require.NotNil(t, plan.ReadyCall)
	return execCtx.RunId(), store, identity
}

func TestMovedToolInput(t *testing.T) {
	runID, stored, original := interruptedSearch(t)
	type input struct{ captureAfter int }
	type expected struct {
		answer string
		status gent.ExecutionStatus
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, test := range []testCase{
		{"all batches", input{0}, expected{"Done", gent.ExecutionFinished}},
		{"snapshot and tail", input{1}, expected{"Done", gent.ExecutionFinished}},
		{"tool ready snapshot", input{len(stored.batches)}, expected{"Done", gent.ExecutionFinished}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var observed []gent.ToolIdentity
			spec := gent.DefineToolSpec[*currentSearch]("search").
				InputCodec("policy.search.input", 2).InputCodecAlias(previousSearchID, 1).
				Description("Find policies.").
				Recovery(func(_ context.Context, req *gent.ToolRecoveryRequest[*currentSearch]) (
					*gent.ToolRecoveryResponse, error,
				) {
					assert.Equal(t, &currentSearch{"coverage"}, req.Input())
					observed = append(observed, req.Identity())
					return &gent.ToolRecoveryResponse{Status: gent.ToolRecoveryCompleted,
						Execution: &gent.ToolExecutionResponse{Status: gent.ToolExecuted,
							Parts: []gent.ContentPart{gent.TextPart("Found coverage.")}}}, nil
				}).MustBuild()
			codecs, err := gent.NewConfiguredCodecRegistry(spec)
			require.NoError(t, err)
			// A reader has no active tool chain. It must still verify every original receipt.
			state := gent.NewRunState(runID)
			view := gent.NewRunView(runID)
			for i, data := range stored.batches {
				checkMovedBatch(t, data, stored.codecs, codecs, view, state)
				if test.input.captureAfter == i+1 {
					snapshot := stored.runStateSnapshot
					if i+1 < len(stored.batches) {
						snapshot, err = codecs.MarshalRunState(state)
						require.NoError(t, err)
					}
					loaded, err := codecs.UnmarshalRunState(snapshot)
					require.NoError(t, err)
					require.Equal(t, gent.RunStateReady, loaded.Status, loaded.Detail)
					state = loaded.State
				}
			}
			checkSearchInputs(t, view, codecs)
			// Only the worker needs a handler. Recovery must inspect the old effect exactly once.
			chain := New().RegisterDeprecatedTool(spec.Bind(func(context.Context, *currentSearch) (
				*gent.ToolExecutionResponse, error,
			) {
				t.Error("repeated an interrupted call")
				return nil, context.Canceled
			}))
			var plan *gent.ToolPlan
			loop := planTestLoop(chain, nil, &plan)
			tail := &toolTestRecorder{codecs: codecs, capture: true}
			runner := executor.NewRunner[string](loop, &gent.Config{
				Codecs: codecs, ToolChain: chain, Recorder: tail,
			})
			value, result, err := runner.Resume(context.Background(), state)
			require.NoError(t, err)
			require.NotNil(t, result)
			assert.Equal(t, test.expected, expected{value, result.Status})
			assert.Equal(t, []gent.ToolIdentity{original}, observed)
			require.Len(t, plan.Results, 1)
			decoded, err := codecs.Decode(*plan.Results[0].Input())
			require.NoError(t, err)
			assert.Equal(t, &currentSearch{"coverage"}, decoded)
			for _, data := range tail.batches {
				applied, err := view.ApplyStoredBatch(data, nil, codecs)
				require.NoError(t, err)
				require.Equal(t, &gent.ApplyStateResult{Status: gent.ApplyApplied}, applied)
			}
			require.NoError(t, gent.ValidateBundle(*view, codecs))
			document, err := codecs.Marshal(view)
			require.NoError(t, err)
			var archive gent.RunView
			require.NoError(t, codecs.Unmarshal(document, &archive))
			checkSearchInputs(t, &archive, codecs)
		})
	}
}

func checkSearchInputs(t *testing.T, view *gent.RunView, codecs *gent.CodecRegistry) {
	t.Helper()
	var inputs []any
	for _, event := range view.Activity {
		switch payload := event.Payload.(type) {
		case *gent.CommonEvent:
			inputs = append(inputs, payload.Data)
		case *gent.BeforeToolCallEvent:
			value, err := codecs.Decode(*payload.Args.(*gent.EncodedValue))
			require.NoError(t, err)
			inputs = append(inputs, value)
		}
	}
	assert.Equal(t, []any{&currentSearch{"coverage"}, &currentSearch{"coverage"}}, inputs)
}

func checkMovedBatch(t *testing.T, data []byte, old, current *gent.CodecRegistry,
	view *gent.RunView, state *gent.RunState,
) {
	t.Helper()
	var original, batch gent.SaveBatch
	require.NoError(t, old.Unmarshal(data, &original))
	require.NoError(t, current.Unmarshal(data, &batch))
	receipt := original.Receipt()
	assert.Equal(t, receipt, batch.Receipt())
	cloned, err := current.Clone(&batch)
	require.NoError(t, err)
	clone := cloned.(*gent.SaveBatch)
	digest, err := gent.BatchDigest(clone, current)
	require.NoError(t, err)
	assert.Equal(t, receipt.BatchId, digest)
	resaved, err := current.Marshal(&batch)
	require.NoError(t, err)
	assert.Equal(t, data, resaved)
	applied, err := state.ApplyStoredBatch(data, &receipt, current)
	require.NoError(t, err)
	require.Equal(t, &gent.ApplyStateResult{Status: gent.ApplyApplied}, applied)
	applied, err = view.Apply(&batch, current)
	require.NoError(t, err)
	require.Equal(t, &gent.ApplyStateResult{Status: gent.ApplyApplied}, applied)
	duplicate, err := view.ApplyStoredBatch(data, &receipt, current)
	require.NoError(t, err)
	assert.Equal(t, &gent.ApplyStateResult{Status: gent.ApplyDuplicate}, duplicate)
	for _, event := range clone.Events {
		if payload, ok := event.Payload.(*gent.CommonEvent); ok {
			payload.Data.(*currentSearch).Query = "changed"
			rejected, err := view.Apply(clone, current)
			require.NoError(t, err)
			assert.Equal(t, &gent.ApplyStateResult{Status: gent.ApplyInvalid,
				Reason: gent.ApplyReasonInvalidData, Detail: "gent: batch digest mismatch"}, rejected)
		}
	}
}

func TestNewToolWritesStableInput(t *testing.T) {
	active := gent.DefineTool("search", func(_ context.Context, input *currentSearch) (
		*gent.ToolExecutionResponse, error,
	) {
		return capturedToolResponse(input.Query, nil)
	}).InputCodec("policy.search.input", 2).InputCodecAlias(previousSearchID, 1).MustBuild()
	chain := New().RegisterTool(active)
	record, execCtx := runNativeTestCall(t, chain, &gent.Config{},
		nativeCall("search", `{"query":"coverage"}`))
	reader := gent.NewCodecRegistry()
	require.NoError(t, reader.RegisterType("policy.search.input", 2, currentSearch{}))
	want, err := reader.Encode(&currentSearch{"coverage"})
	require.NoError(t, err)
	require.Equal(t, &want, record.Input())
	var arguments []any
	for _, event := range toolEvents(t, execCtx) {
		switch payload := event.Payload.(type) {
		case *gent.BeforeToolCallEvent:
			arguments = append(arguments, payload.Args)
		case *gent.AfterToolCallEvent:
			arguments = append(arguments, payload.Args)
		}
	}
	assert.Equal(t, []any{&want, &want}, arguments)
}
