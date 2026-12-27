package models

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/rickchristie/gent/output"
	"github.com/rickchristie/gent/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Check the bytes that reach Responses. A sorted list of names alone would miss a
// changed description or schema. Each worker rebuilds its own registrations.
func TestResponsesToolOrder(t *testing.T) {
	type input struct {
		chain             string
		reverse, fallback bool
	}
	type expected struct {
		before, after []string
		equal         bool
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	base := []string{"search_policies", "get_policy"}
	reversed := []string{"get_policy", "search_policies"}
	js := []string{"search_policies", "get_policy", "run_code"}
	search := []string{"tool_registry_search", "execute_tool", "search_policies", "get_policy"}
	for _, tc := range []testCase{
		{"registry", input{chain: "registry"}, expected{base, base, true}},
		{"selection", input{chain: "catalog"}, expected{base, base, true}},
		{"pinned", input{chain: "search"}, expected{search, search, true}},
		{"program", input{chain: "js"}, expected{js, js, true}},
		{"new order", input{chain: "catalog", reverse: true}, expected{base, reversed, false}},
		{"plain reply", input{chain: "catalog", fallback: true}, expected{base, base, false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var previous []json.RawMessage
			for range 2 {
				tools := toolOrderRequests(t, func(restored bool) gent.ToolChain {
					return buildOrderedTools(t, tc.in.chain, tc.in.reverse && restored, tc.in.fallback)
				})
				require.Len(t, tools, 3)
				if previous != nil {
					assert.Equal(t, previous, tools)
				}
				previous = tools
				assert.Equal(t, tools[1], tools[2])
				if tc.want.equal {
					assert.Equal(t, tools[0], tools[1])
				} else {
					assert.NotEqual(t, tools[0], tools[1])
				}
				for i, raw := range tools {
					var definitions []struct {
						Name         string
						OutputSchema json.RawMessage `json:"output_schema"`
					}
					require.NoError(t, json.Unmarshal(raw, &definitions))
					var names []string
					for _, definition := range definitions {
						names = append(names, definition.Name)
					}
					want := tc.want.after
					if i == 0 {
						want = tc.want.before
					}
					require.Equal(t, want, names)
					// A plain reply changes where OpenAI can accept the advertised output schema.
					assert.Equal(t, tc.in.fallback && i == 0, definitions[0].OutputSchema != nil)
				}
			}
		})
	}
}

func buildOrderedTools(t *testing.T, kind string, reverse, fallback bool) gent.ToolChain {
	t.Helper()
	registry := toolchain.New()
	catalog := toolchain.NewCatalog()
	search := toolchain.NewSearch(toolchain.SearchHintDomainCategories).
		RegisterEngine(toolchain.NewRegexToolSearcher())
	handler := func(context.Context, gent.LoopData, *responseInput) (
		*gent.ToolExecutionResponse, error,
	) {
		return capturedToolResponse("Plain reply.", nil)
	}
	var selection []gent.ToolConfig
	for _, name := range []string{"search_policies", "old", "get_policy"} {
		builder := gent.DefineToolSpec[*responseInput](name).Description("Read " + name)
		if fallback && name == "search_policies" {
			builder.OutputSchemaFrom(responseOutput{})
		}
		spec := builder.MustBuild()
		require.NoError(t, toolchain.RegisterTool(catalog, spec, func(
			ctx context.Context, data gent.LoopData, in *responseInput, _ gent.BasicToolConfig,
		) (*gent.ToolExecutionResponse, error) {
			return handler(ctx, data, in)
		}))
		selection = append(selection, gent.BasicToolConfig{Id: name, Deprecated: name == "old"})
		if name == "old" {
			registry.RegisterDeprecatedTool(spec.Bind(handler))
			search.RegisterDeprecatedTool(spec.Bind(handler))
			continue
		}
		registry.RegisterTool(spec.Bind(handler))
		search.RegisterTool(spec.Bind(handler))
	}
	switch kind {
	case "search":
		search.Pin("get_policy").Pin("search_policies")
		require.NoError(t, search.Initialize())
		return search
	case "js":
		return toolchain.NewJsToolChainWrapper(registry)
	case "catalog":
		if reverse {
			selection[0], selection[2] = selection[2], selection[0]
		}
		saved, err := catalog.Encode(selection)
		require.NoError(t, err)
		raw, err := json.Marshal(saved)
		require.NoError(t, err)
		var loaded []*toolchain.SavedTool
		require.NoError(t, json.Unmarshal(raw, &loaded))
		chain, err := catalog.Build(loaded)
		require.NoError(t, err)
		return chain
	default:
		return registry
	}
}

func toolOrderRequests(t *testing.T, build func(bool) gent.ToolChain) []json.RawMessage {
	t.Helper()
	var tools []json.RawMessage
	transport := responseTransport(func(req *http.Request) (*http.Response, error) {
		var body struct{ Tools json.RawMessage }
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			return nil, err
		}
		tools = append(tools, body.Tools)
		if len(tools) == 1 {
			return sseResponse(`{"type":"response.completed","response":{"status":"completed","output":[
 {"type":"function_call","id":"item-1","call_id":"call-1","name":"search_policies",
 "arguments":"{\"id\":\"abc\"}","status":"completed"}]}}`), nil
		}
		return sseResponse(`{"type":"response.completed","response":{"status":"completed","output":[
 {"type":"message","id":"answer","role":"assistant",
 "content":[{"type":"output_text","text":"Done."}]}]}}`), nil
	})
	worker := func(restored bool) (*react.Agent[string], *gent.Config) {
		model := NewResponses(&ResponsesConfig{Provider: "openai", Model: "fixture",
			BaseURL: "https://fixture.invalid/v1", HTTPClient: &http.Client{Transport: transport}})
		return react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
			&gent.Config{Runtime: tt.Runtime(model), ToolChain: build(restored)}
	}
	loop, cfg := worker(false)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cfg.Codecs = gent.NewCodecRegistry()
	store := &modelTestStore{codecs: cfg.Codecs, afterSave: func(batch *gent.SaveBatch) {
		if batch.Checkpoint != nil && batch.Checkpoint.Phase == gent.PhaseIterationCompleted {
			cancel()
		}
	}}
	cfg.Recorder = store
	runner, execCtx := newModelExecution(t, ctx, loop, cfg)
	_, result, err := runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Start.")))
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, result)
	require.Len(t, tools, 1)
	loop, cfg = worker(true)
	runner, execCtx = restoreModelExecution(t, t.Context(), loop, cfg, store.saved)
	answer, result, err := runner.Continue(execCtx)
	require.NoError(t, err)
	assert.Equal(t, "Done.", answer)
	assert.Equal(t, gent.ExecutionFinished, result.Status)
	answer, result, err = runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Next.")))
	require.NoError(t, err)
	assert.Equal(t, "Done.", answer)
	assert.Equal(t, gent.ExecutionFinished, result.Status)
	return tools
}
