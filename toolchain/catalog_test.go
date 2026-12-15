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

var errNoArea = errors.New("a search area is required")

func validateSearch(config *searchConfig) error {
	if len(config.Areas) == 0 {
		return errNoArea
	}
	return nil
}

func bindSearch(config *searchConfig) gent.ToolHandler[*currentSearch] {
	return func(_ context.Context, input *currentSearch) (*gent.ToolExecutionResponse, error) {
		return capturedToolResponse(config.Areas[0]+"/"+input.Query, nil)
	}
}

func searchSpec() *gent.ToolSpec[*currentSearch] {
	return gent.DefineToolSpec[*currentSearch]("search").InputCodec("policy.search.input", 2).
		InputCodecAlias(previousSearchID, 1).Description("Find policies.").MustBuild()
}

func policyCatalog(t *testing.T) *Catalog {
	t.Helper()
	catalog := NewCatalog()
	require.NoError(t, RegisterTool(catalog, searchSpec(), validateSearch, bindSearch))
	for _, id := range []string{"read", "list"} {
		spec := gent.DefineToolSpec[struct{}](id).MustBuild()
		require.NoError(t, RegisterTool(catalog, spec, func(readConfig) error { return nil },
			func(config readConfig) gent.ToolHandler[struct{}] {
				return func(context.Context, struct{}) (*gent.ToolExecutionResponse, error) {
					return capturedToolResponse(config.Tool, nil)
				}
			}))
	}
	return catalog
}

func TestCatalogSelection(t *testing.T) {
	catalog := policyCatalog(t)
	type input struct {
		configs []ToolConfig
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
		{"active", input{[]ToolConfig{
			readConfig{"list"}, &searchConfig{Areas: []string{"sales"}}, readConfig{"read"},
		}}, expected{
			`[{"Id":"list","Config":{"tool":"list"}},{"Id":"search","Config":{"allowedAreas":["sales"]}},` +
				`{"Id":"read","Config":{"tool":"read"}}]`,
			[]string{"list", "search", "read"}, "sales/refunds",
		}},
		{"deprecated", input{[]ToolConfig{
			&searchConfig{[]string{"support"}, true}, readConfig{"list"},
		}}, expected{
			`[{"Id":"search","Config":{"allowedAreas":["support"],"deprecated":true}},` +
				`{"Id":"list","Config":{"tool":"list"}}]`,
			[]string{"list"}, "support/refunds",
		}},
		{"omitted", input{[]ToolConfig{readConfig{"read"}}}, expected{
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

func TestCatalogChecksAllSettingsBeforeBinding(t *testing.T) {
	catalog := NewCatalog()
	var checked, bound []*searchConfig
	err := RegisterTool(catalog, searchSpec(), func(config *searchConfig) error {
		checked = append(checked, config)
		return validateSearch(config)
	}, func(config *searchConfig) gent.ToolHandler[*currentSearch] {
		bound = append(bound, config)
		return bindSearch(config)
	})
	require.NoError(t, err)
	config := &searchConfig{Areas: []string{"sales"}}
	saved, err := catalog.Encode([]ToolConfig{config})
	require.NoError(t, err)
	assert.Equal(t, []*searchConfig{config}, checked)
	assert.Empty(t, bound)

	chain, err := catalog.Build(saved)
	require.NoError(t, err)
	assert.Equal(t, []*searchConfig{config, config}, checked)
	assert.Equal(t, []*searchConfig{config}, bound)
	assert.NotSame(t, config, bound[0])
	assert.Same(t, checked[1], bound[0])

	// Model arguments cannot set, replace or see the caller's permission fields.
	spec := searchSpec()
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
		allowed := executeNativeTestCall(t, chain, execCtx,
			nativeCall("search", `{"query":"rate"}`))
		assert.Equal(t, "sales/rate", recordText(allowed))
	})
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
			saved, err := catalog.Encode([]ToolConfig{config})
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
