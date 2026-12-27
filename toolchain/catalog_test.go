package toolchain

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type searchConfig struct {
	Areas      []string `json:"allowedAreas"`
	Deprecated bool     `json:"deprecated,omitempty"`
}

func (*searchConfig) ToolId() string       { return "search" }
func (c *searchConfig) IsDeprecated() bool { return c.Deprecated }

// Some tools share a value configuration. The worker still checks the ID inside the JSON.
type readConfig struct {
	Tool string `json:"tool"`
}

func (c readConfig) ToolId() string   { return c.Tool }
func (readConfig) IsDeprecated() bool { return false }
func (readConfig) Validate() error    { return nil }

var errNoArea = errors.New("a search area is required")

func (config *searchConfig) Validate() error {
	if len(config.Areas) == 0 {
		return errNoArea
	}
	return nil
}

func searchPolicies(
	_ context.Context, _ gent.LoopData, input *currentSearch, config *searchConfig,
) (*gent.ToolExecutionResponse, error) {
	return capturedToolResponse(config.Areas[0]+"/"+input.Query, nil)
}

func readTool(
	_ context.Context, _ gent.LoopData, _ struct{}, config readConfig,
) (*gent.ToolExecutionResponse, error) {
	return capturedToolResponse(config.Tool, nil)
}

func searchSpec() *gent.ToolSpec[*currentSearch] {
	return gent.DefineToolSpec[*currentSearch]("search").InputCodec("policy.search.input", 2).
		Description("Find policies.").MustBuild()
}

func policyCatalog(t *testing.T) *Catalog {
	t.Helper()
	catalog := NewCatalog()
	require.NoError(t, RegisterTool(catalog, searchSpec(), searchPolicies))
	for _, id := range []string{"read", "list"} {
		spec := gent.DefineToolSpec[struct{}](id).MustBuild()
		require.NoError(t, RegisterTool(catalog, spec, readTool))
	}
	return catalog
}

func TestCatalogSelection(t *testing.T) {
	catalog := policyCatalog(t)
	type input struct {
		configs []gent.ToolConfig
	}
	type expected struct {
		document string
		names    []string
		response string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, test := range []testCase{
		{"empty", input{}, expected{document: "[]"}},
		{"active", input{[]gent.ToolConfig{
			readConfig{"list"}, &searchConfig{Areas: []string{"sales"}}, readConfig{"read"},
		}}, expected{
			`[{"Id":"list","Config":{"tool":"list"}},{"Id":"search","Config":{"allowedAreas":["sales"]}},` +
				`{"Id":"read","Config":{"tool":"read"}}]`,
			[]string{"list", "search", "read"}, "sales/refunds",
		}},
		{"deprecated", input{[]gent.ToolConfig{
			&searchConfig{[]string{"support"}, true}, readConfig{"list"},
		}}, expected{
			`[{"Id":"search","Config":{"allowedAreas":["support"],"deprecated":true}},` +
				`{"Id":"list","Config":{"tool":"list"}}]`,
			[]string{"list"}, "support/refunds",
		}},
		{"omitted", input{[]gent.ToolConfig{readConfig{"read"}}}, expected{
			`[{"Id":"read","Config":{"tool":"read"}}]`, []string{"read"},
			gent.DefaultSteeringMessages().ToolUnavailable,
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			saved, err := catalog.Encode(test.input.configs)
			require.NoError(t, err)
			for _, config := range test.input.configs {
				if search, ok := config.(*searchConfig); ok {
					search.Areas[0] = "changed after admission"
				}
			}
			document, err := json.Marshal(saved)
			require.NoError(t, err)
			assert.Equal(t, test.expected.document, string(document))

			var loaded []*SavedTool
			require.NoError(t, json.Unmarshal(document, &loaded))
			worker := policyCatalog(t)
			codecs, err := gent.NewConfiguredCodecRegistry(worker)
			require.NoError(t, err)
			chain, err := worker.Build(loaded)
			require.NoError(t, err)
			if len(loaded) == 0 {
				assert.Nil(t, chain)
				return
			}
			record, execCtx := runNativeTestCall(t, chain, &gent.Config{Codecs: codecs},
				nativeCall("search", `{"query":"refunds"}`))
			assert.Equal(t, test.expected.names, nativeNames(t, chain, execCtx))
			assert.Equal(t, test.expected.response, recordText(record))
		})
	}
}

func TestCatalogSeparatesModelInputAndConfiguration(t *testing.T) {
	catalog := NewCatalog()
	spec := searchSpec()
	var received []*searchConfig
	err := RegisterTool(catalog, spec, func(
		ctx context.Context, data gent.LoopData, input *currentSearch, config *searchConfig,
	) (*gent.ToolExecutionResponse, error) {
		received = append(received, config)
		return searchPolicies(ctx, data, input, config)
	})
	require.NoError(t, err)
	config := &searchConfig{Areas: []string{"sales"}}
	saved, err := catalog.Encode([]gent.ToolConfig{config})
	require.NoError(t, err)
	chain, err := catalog.Build(saved)
	require.NoError(t, err)
	assert.Empty(t, received)

	// Model arguments cannot set, replace or see the caller's permission fields.
	execCtx := newExecCtx(t)
	defer execCtx.Release()
	definitions, err := chain.NativeTools(execCtx)
	require.NoError(t, err)
	assert.Equal(t, []*gent.ToolDefinition{{Type: "function", Function: &gent.FunctionDefinition{
		Name: "search", Description: "Find policies.", Parameters: spec.ParameterSchema(),
	}}}, definitions)
	runToolScenario(t, chain, &gent.Config{}, func(execCtx *gent.ExecutionContext) {
		invalid := executeNativeTestCall(t, chain, execCtx,
			nativeCall("search", `{"query":"rate","allowedAreas":["private"]}`))
		assert.Equal(t, gent.ToolInvalidArguments, invalid.Execution().Status)
		assert.Empty(t, received)
		allowed := executeNativeTestCall(t, chain, execCtx,
			nativeCall("search", `{"query":"rate"}`))
		assert.Equal(t, "sales/rate", recordText(allowed))
	})
	require.Equal(t, []*searchConfig{config}, received)
	assert.NotSame(t, config, received[0])
}

func TestCatalogBasicToolConfig(t *testing.T) {
	// An existing selection stays the same when a worker adds another tool at startup.
	stored := NewCatalog()
	handler := func(
		_ context.Context, _ gent.LoopData, _ struct{}, config gent.BasicToolConfig,
	) (*gent.ToolExecutionResponse, error) {
		return capturedToolResponse(config.Id, nil)
	}
	for _, id := range []string{"clock", "status"} {
		spec := gent.DefineToolSpec[struct{}](id).MustBuild()
		require.NoError(t, RegisterTool(stored, spec, handler))
	}
	saved, err := stored.Encode([]gent.ToolConfig{
		gent.BasicToolConfig{Id: "clock"},
		gent.BasicToolConfig{Id: "status", Deprecated: true},
	})
	require.NoError(t, err)
	require.Equal(t, []*SavedTool{
		{Id: "clock", Config: json.RawMessage(`{"id":"clock"}`)},
		{Id: "status", Config: json.RawMessage(`{"id":"status","deprecated":true}`)},
	}, saved)

	worker := NewCatalog()
	for _, id := range []string{"calendar", "clock", "status"} {
		spec := gent.DefineToolSpec[struct{}](id).MustBuild()
		require.NoError(t, RegisterTool(worker, spec, handler))
	}
	chain, err := worker.Build(saved)
	require.NoError(t, err)
	type input struct{ id string }
	type expected struct{ response string }
	type testCase struct {
		input    input
		expected expected
	}
	for _, test := range []testCase{
		{input{"clock"}, expected{"clock"}},
		{input{"status"}, expected{"status"}},
		{input{"calendar"}, expected{gent.DefaultSteeringMessages().ToolUnavailable}},
	} {
		t.Run(test.input.id, func(t *testing.T) {
			record, execCtx := runNativeTestCall(t, chain, &gent.Config{},
				nativeCall(test.input.id, `{}`))
			assert.Equal(t, []string{"clock"}, nativeNames(t, chain, execCtx))
			assert.Equal(t, test.expected.response, recordText(record))
		})
	}
}

func TestCatalogConcurrentWorkers(t *testing.T) {
	catalog := policyCatalog(t)
	type input struct {
		area       string
		deprecated bool
	}
	type expected struct {
		tools []string
		reply string
	}
	type testCase struct {
		input    input
		expected expected
	}
	for _, test := range []testCase{
		{input{"sales", true}, expected{nil, "sales/policy"}},
		{input{"support", false}, expected{[]string{"search"}, "support/policy"}},
		{input{"finance", false}, expected{[]string{"search"}, "finance/policy"}},
	} {
		t.Run(test.input.area, func(t *testing.T) {
			t.Parallel()
			config := &searchConfig{[]string{test.input.area}, test.input.deprecated}
			saved, err := catalog.Encode([]gent.ToolConfig{config})
			require.NoError(t, err)
			chain, err := catalog.Build(saved)
			require.NoError(t, err)
			codecs, err := gent.NewConfiguredCodecRegistry(catalog)
			require.NoError(t, err)
			record, execCtx := runNativeTestCall(t, chain, &gent.Config{Codecs: codecs},
				nativeCall("search", `{"query":"policy"}`))
			assert.Equal(t, test.expected, expected{
				nativeNames(t, chain, execCtx), recordText(record),
			})
		})
	}
}
