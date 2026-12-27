package toolchain

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCatalogRegistrationErrors(t *testing.T) {
	catalog := NewCatalog()
	type input struct {
		register func() error
	}
	type expected struct{ message string }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	var missing gent.ToolHandler[*currentSearch, *searchConfig]
	for _, test := range []testCase{
		{"missing spec", input{func() error {
			return RegisterTool(catalog, nil, searchPolicies)
		}}, expected{"toolchain: a built tool specification is required"}},
		{"missing handler", input{func() error {
			return RegisterTool(catalog, searchSpec(), missing)
		}}, expected{`toolchain: tool "search" requires a handler`}},
		{"interface", input{func() error {
			return RegisterTool(catalog, searchSpec(), func(
				context.Context, gent.LoopData, *currentSearch, gent.ToolConfig,
			) (*gent.ToolExecutionResponse, error) {
				return nil, context.Canceled
			})
		}}, expected{`toolchain: tool "search" requires a concrete configuration type`}},
	} {
		t.Run(test.name, func(t *testing.T) {
			assert.EqualError(t, test.input.register(), test.expected.message)
		})
	}
	require.NoError(t, RegisterTool(catalog, searchSpec(), searchPolicies))
	other := gent.DefineToolSpec[struct{}]("search").MustBuild()
	err := RegisterTool(catalog, other, readTool)
	assert.EqualError(t, err, `toolchain: duplicate tool "search"`)
	saved, err := catalog.Encode([]gent.ToolConfig{&searchConfig{Areas: []string{"support"}}})
	require.NoError(t, err)
	assert.Equal(t, []*SavedTool{{"search", json.RawMessage(`{"allowedAreas":["support"]}`)}}, saved)
}

func TestCatalogEncodeErrors(t *testing.T) {
	catalog := policyCatalog(t)
	type input struct{ config gent.ToolConfig }
	type expected struct {
		message string
		cause   error
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	const prefix = `toolchain: encode tool "search" configuration: `
	for _, test := range []testCase{
		{"absent", input{}, expected{"toolchain: missing configuration at index 1", nil}},
		{"typed nil", input{(*searchConfig)(nil)},
			expected{"toolchain: missing configuration at index 1", nil}},
		{"unknown", input{readConfig{"send"}}, expected{`toolchain: unknown tool "send"`, nil}},
		{"duplicate", input{readConfig{"read"}},
			expected{`toolchain: duplicate selection of tool "read"`, nil}},
		{"wrong type", input{readConfig{"search"}},
			expected{prefix + "got toolchain.readConfig, want *toolchain.searchConfig", nil}},
		{"scope", input{&searchConfig{}}, expected{prefix + "a search area is required", errNoArea}},
	} {
		t.Run(test.name, func(t *testing.T) {
			saved, err := catalog.Encode([]gent.ToolConfig{readConfig{"read"}, test.input.config})
			assert.Nil(t, saved)
			assert.EqualError(t, err, test.expected.message)
			if test.expected.cause != nil {
				assert.ErrorIs(t, err, test.expected.cause)
			}
		})
	}
}

func TestCatalogBuildErrors(t *testing.T) {
	calls := 0
	catalog := NewCatalog()
	require.NoError(t, RegisterTool(catalog, searchSpec(), func(
		ctx context.Context, data gent.LoopData, input *currentSearch, config *searchConfig,
	) (*gent.ToolExecutionResponse, error) {
		calls++
		return searchPolicies(ctx, data, input, config)
	}))
	read := gent.DefineToolSpec[struct{}]("read").MustBuild()
	require.NoError(t, RegisterTool(catalog, read, readTool))
	first := &SavedTool{"search", json.RawMessage(`{"allowedAreas":["sales"]}`)}
	type input struct{ saved *SavedTool }
	type expected struct{ message string }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	const prefix = `toolchain: load tool "read" configuration: `
	const invalid = prefix + "expected one non-null UTF-8 JSON value"
	item := func(value string) input { return input{&SavedTool{"read", json.RawMessage(value)}} }
	for _, test := range []testCase{
		{"absent", input{}, expected{"toolchain: missing saved tool at index 1"}},
		{"unknown", input{&SavedTool{Id: "send"}}, expected{`toolchain: unknown tool "send"`}},
		{"duplicate", input{first},
			expected{`toolchain: duplicate selection of tool "search"`}},
		{"empty", item(""), expected{invalid}},
		{"null", item(" null "), expected{invalid}},
		{"malformed", item("{"), expected{invalid}},
		{"invalid UTF-8", item("{\"tool\":\"\xff\"}"), expected{invalid}},
		{"second value", item(`{"tool":"read"} {}`), expected{invalid}},
		{"new restriction", item(`{"tool":"read","region":"east"}`),
			expected{prefix + `json: unknown field "region"`}},
		{"duplicate field", item(`{"tool":"list","to\u006fl":"read"}`),
			expected{prefix + `duplicate configuration field "tool"`}},
		{"case override", item(`{"tool":"list","Tool":"read"}`),
			expected{prefix + `json: unknown field "Tool"`}},
		{"mismatched ID", item(`{"tool":"search"}`),
			expected{prefix + `configuration identifies tool "search"`}},
	} {
		t.Run(test.name, func(t *testing.T) {
			chain, err := catalog.Build([]*SavedTool{first, test.input.saved})
			assert.Nil(t, chain)
			assert.EqualError(t, err, test.expected.message)
			assert.Equal(t, 0, calls)
		})
	}
	chain, err := catalog.Build([]*SavedTool{{"search", json.RawMessage(`{"allowedAreas":[]}`)}})
	assert.Nil(t, chain)
	assert.EqualError(t, err,
		`toolchain: load tool "search" configuration: a search area is required`)
	assert.ErrorIs(t, err, errNoArea)
	assert.Equal(t, 0, calls)
	chain, err = catalog.Build([]*SavedTool{first})
	require.NoError(t, err)
	require.NotNil(t, chain)
	assert.Equal(t, 0, calls)
}

type storageConfig struct {
	Deprecated bool             `json:"-"`
	Scope      string           `json:"-"`
	Orders     []string         `json:"orders,omitempty"`
	Limits     []map[string]int `json:"limits,omitempty"`
	Readers    []*readConfig    `json:"readers,omitempty"`
}

func (storageConfig) ToolId() string       { return "store" }
func (c storageConfig) IsDeprecated() bool { return c.Deprecated }
func (storageConfig) Validate() error      { return nil }

func TestCatalogChecksStoredPermissions(t *testing.T) {
	catalog := NewCatalog()
	spec := gent.DefineToolSpec[*currentSearch]("store").MustBuild()
	var received []storageConfig
	err := RegisterTool(catalog, spec, func(
		ctx context.Context, data gent.LoopData, input *currentSearch, config storageConfig,
	) (*gent.ToolExecutionResponse, error) {
		received = append(received, config)
		return searchPolicies(ctx, data, input, &searchConfig{Areas: config.Orders})
	})
	require.NoError(t, err)
	type input struct{ config storageConfig }
	type expected struct{ message string }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	const prefix = `toolchain: encode tool "store" configuration: JSON does not preserve `
	const changed = prefix + "the settings of toolchain.storageConfig"
	for _, test := range []testCase{
		{"lost flag", input{storageConfig{Deprecated: true}},
			expected{prefix + "the tool's deprecation status"}},
		{"hidden scope", input{storageConfig{Scope: "east"}}, expected{changed}},
		{"empty means deny", input{storageConfig{Orders: []string{}}}, expected{changed}},
		{"invalid name", input{storageConfig{Orders: []string{"\xff"}}}, expected{changed}},
	} {
		t.Run(test.name, func(t *testing.T) {
			saved, err := catalog.Encode([]gent.ToolConfig{test.input.config})
			assert.Nil(t, saved)
			assert.EqualError(t, err, test.expected.message)
		})
	}
	raw := json.RawMessage(`{"readers":[{"tool":"read","scope":"local"}]}`)
	chain, err := catalog.Build([]*SavedTool{{"store", raw}})
	assert.Nil(t, chain)
	assert.EqualError(t, err,
		`toolchain: load tool "store" configuration: json: unknown field "scope"`)
	assert.Empty(t, received)

	settings := storageConfig{
		Orders:  []string{"ABC"},
		Limits:  []map[string]int{{"west": 9007199254740993, "West": 1}},
		Readers: []*readConfig{{"read"}},
	}
	saved, err := catalog.Encode([]gent.ToolConfig{settings})
	require.NoError(t, err)
	for range 2 {
		chain, err = catalog.Build(saved)
		require.NoError(t, err)
		record, _ := runNativeTestCall(t, chain, &gent.Config{},
			nativeCall("store", `{"query":"policy"}`))
		assert.Equal(t, "ABC/policy", recordText(record))
	}
	require.Equal(t, []storageConfig{settings, settings}, received)
	received[0].Orders[0] = "changed"
	received[0].Limits[0]["west"] = 0
	received[0].Readers[0].Tool = "other"
	assert.Equal(t, settings, received[1])
}
