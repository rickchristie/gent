package toolchain

import (
	"context"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/executor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCatalogKeepsHistoricalInputsWithoutActivatingTools(t *testing.T) {
	runID, stored, original := interruptedSearch(t)
	catalog := NewCatalog()
	var recovered []gent.ToolIdentity
	spec := gent.DefineToolSpec[*currentSearch]("search").
		InputCodec("policy.search.input", 2).InputCodecAlias(previousSearchID, 1).
		Recovery(func(_ context.Context, request *gent.ToolRecoveryRequest[*currentSearch]) (
			*gent.ToolRecoveryResponse, error,
		) {
			recovered = append(recovered, request.Identity())
			assert.Equal(t, &currentSearch{"coverage"}, request.Input())
			return &gent.ToolRecoveryResponse{Status: gent.ToolRecoveryCompleted,
				Execution: &gent.ToolExecutionResponse{Status: gent.ToolExecuted,
					Parts: []gent.ContentPart{gent.TextPart("Found coverage.")}}}, nil
		}).MustBuild()
	bindings := 0
	err := RegisterTool(catalog, spec, validateSearch,
		func(*searchConfig) gent.ToolHandler[*currentSearch] {
			bindings++
			return func(context.Context, *currentSearch) (*gent.ToolExecutionResponse, error) {
				t.Error("repeated the interrupted operation")
				return nil, context.Canceled
			}
		})
	require.NoError(t, err)
	// The archive service has no handler. Verify original receipts and read the renamed input.
	codecs, err := gent.NewConfiguredCodecRegistry(catalog)
	require.NoError(t, err)
	view, state := gent.NewRunView(runID), gent.NewRunState(runID)
	for _, document := range stored.batches {
		checkMovedBatch(t, document, stored.codecs, codecs, view, state)
	}
	checkSearchInputs(t, view, codecs)
	assert.Equal(t, 0, bindings)

	// A worker retains the old name only for direct calls and recovery.
	selection, err := catalog.Encode([]ToolConfig{&searchConfig{[]string{"support"}, true}})
	require.NoError(t, err)
	chain, err := catalog.Build(selection)
	require.NoError(t, err)
	assert.Equal(t, 1, bindings)
	worker, err := gent.NewConfiguredCodecRegistry(catalog, chain)
	require.NoError(t, err)
	loaded, err := worker.UnmarshalRunState(stored.runStateSnapshot)
	require.NoError(t, err)
	require.Equal(t, gent.RunStateReady, loaded.Status, loaded.Detail)
	tail := &toolTestRecorder{codecs: worker}
	var plan *gent.ToolPlan
	runner := executor.NewRunner[string](planTestLoop(chain, nil, &plan), &gent.Config{
		Codecs: worker, ToolChain: chain, Recorder: tail,
	})
	answer, result, err := runner.Resume(context.Background(), loaded.State)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, "Done", answer)
	assert.Equal(t, gent.ExecutionFinished, result.Status)
	assert.Equal(t, []gent.ToolIdentity{original}, recovered)
	require.Len(t, plan.Results, 1)
	assert.Equal(t, gent.ToolResponseRecovery, plan.Results[0].Kind())
	require.NotEmpty(t, tail.batches)
	for _, document := range tail.batches {
		applied, err := view.ApplyStoredBatch(document, nil, codecs)
		require.NoError(t, err)
		require.Equal(t, &gent.ApplyStateResult{Status: gent.ApplyApplied}, applied)
	}
	require.NoError(t, gent.ValidateBundle(*view, codecs))
}

func TestCatalogRegistrationConflict(t *testing.T) {
	catalog := policyCatalog(t)
	conflict := gent.DefineToolSpec[currentSearch]("renamed").
		InputCodec("different.input", 1).MustBuild()
	require.NoError(t, RegisterTool(catalog, conflict, func(readConfig) error { return nil },
		func(readConfig) gent.ToolHandler[currentSearch] { return nil }))
	codecs, err := gent.NewConfiguredCodecRegistry(catalog)
	assert.Nil(t, codecs)
	assert.EqualError(t, err, `gent: register codec provider 0 (*toolchain.Catalog): `+
		`tool "renamed" input: gent: type toolchain.currentSearch already registered as `+
		`"policy.search.input" version 2`)
}

// A wrapper can replace a tool's input contract. Its own schema must be the one enforced.
type restrictedSearch struct {
	gent.Tool[*currentSearch]
}

func (restrictedSearch) ParameterSchema() map[string]any {
	return map[string]any{
		"type": "object", "properties": map[string]any{"query": map[string]any{"const": "local"}},
	}
}

func TestBoundToolReusesOnlyItsOwnInputSchema(t *testing.T) {
	catalog := NewCatalog()
	spec := searchSpec()
	require.NoError(t, RegisterTool(catalog, spec, validateSearch, bindSearch))
	config := &searchConfig{Areas: []string{"sales"}}
	saved, err := catalog.Encode([]ToolConfig{config})
	require.NoError(t, err)
	first, err := catalog.Build(saved)
	require.NoError(t, err)
	second, err := catalog.Build(saved)
	require.NoError(t, err)
	validated := first.GetToolSchema("search")
	require.NotNil(t, validated)
	assert.Same(t, validated, second.GetToolSchema("search"))
	handler := bindSearch(config)
	search := NewSearch(SearchHintDomainCategories).RegisterTool(spec.Bind(handler))
	assert.Same(t, validated, search.GetToolSchema("search"))
	native := New().RegisterTool(spec.Bind(handler))
	assert.Same(t, validated, native.GetToolSchema("search"))

	restricted := New().RegisterTool(restrictedSearch{spec.Bind(handler)})
	assert.NotSame(t, validated, restricted.GetToolSchema("search"))
	call := nativeCall("search", `{"query":"general"}`)
	record, _ := runNativeTestCall(t, restricted, &gent.Config{}, call)
	assert.Equal(t, gent.ToolInvalidArguments, record.Execution().Status)
	record, _ = runNativeTestCall(t, second, &gent.Config{}, call)
	assert.Equal(t, "sales/general", recordText(record))
}
