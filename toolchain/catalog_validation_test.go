package toolchain

import (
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
	const callbacks = `toolchain: tool "search" requires a validator and a binding function`
	for _, test := range []testCase{
		{"missing spec", input{func() error {
			return RegisterTool(catalog, nil, validateSearch, bindSearch)
		}}, expected{"toolchain: a built tool specification is required"}},
		{"missing validator", input{func() error {
			return RegisterTool(catalog, searchSpec(), nil, bindSearch)
		}}, expected{callbacks}},
		{"missing binding", input{func() error {
			return RegisterTool(catalog, searchSpec(), validateSearch, nil)
		}}, expected{callbacks}},
		{"interface", input{func() error {
			return RegisterTool(catalog, searchSpec(), func(ToolConfig) error { return nil },
				func(ToolConfig) gent.ToolHandler[*currentSearch] { return nil })
		}}, expected{`toolchain: tool "search" requires a concrete configuration type`}},
	} {
		t.Run(test.name, func(t *testing.T) {
			assert.EqualError(t, test.input.register(), test.expected.message)
		})
	}
	require.NoError(t, RegisterTool(catalog, searchSpec(), validateSearch, bindSearch))
	other := gent.DefineToolSpec[struct{}]("search").MustBuild()
	err := RegisterTool(catalog, other, func(readConfig) error { return nil },
		func(readConfig) gent.ToolHandler[struct{}] { return nil })
	assert.EqualError(t, err, `toolchain: duplicate tool "search"`)
	saved, err := catalog.Encode([]ToolConfig{&searchConfig{Areas: []string{"support"}}})
	require.NoError(t, err)
	assert.Equal(t, []*SavedTool{{"search", json.RawMessage(`{"allowedAreas":["support"]}`)}}, saved)
}

func TestCatalogEncodeErrors(t *testing.T) {
	catalog := policyCatalog(t)
	type input struct{ config ToolConfig }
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
			saved, err := catalog.Encode([]ToolConfig{readConfig{"read"}, test.input.config})
			assert.Nil(t, saved)
			assert.EqualError(t, err, test.expected.message)
			if test.expected.cause != nil {
				assert.ErrorIs(t, err, test.expected.cause)
			}
		})
	}
}

func TestCatalogBuildErrors(t *testing.T) {
	bound := 0
	catalog := NewCatalog()
	require.NoError(t, RegisterTool(catalog, searchSpec(), validateSearch,
		func(config *searchConfig) gent.ToolHandler[*currentSearch] {
			bound++
			return bindSearch(config)
		}))
	read := gent.DefineToolSpec[struct{}]("read").MustBuild()
	require.NoError(t, RegisterTool(catalog, read, func(readConfig) error { return nil },
		func(readConfig) gent.ToolHandler[struct{}] {
			bound++
			return nil
		}))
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
			assert.Equal(t, 0, bound)
		})
	}
	chain, err := catalog.Build([]*SavedTool{{"search", json.RawMessage(`{"allowedAreas":[]}`)}})
	assert.Nil(t, chain)
	assert.EqualError(t, err,
		`toolchain: load tool "search" configuration: a search area is required`)
	assert.ErrorIs(t, err, errNoArea)
	assert.Equal(t, 0, bound)
	chain, err = catalog.Build([]*SavedTool{{"read", json.RawMessage(`{"tool":"read"}`)}})
	assert.Nil(t, chain)
	assert.EqualError(t, err, `toolchain: tool "read" binding returned a nil handler`)
	assert.Equal(t, 1, bound)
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

func TestCatalogChecksStoredPermissions(t *testing.T) {
	catalog := NewCatalog()
	spec := gent.DefineToolSpec[*currentSearch]("store").MustBuild()
	var bound []storageConfig
	err := RegisterTool(catalog, spec, func(storageConfig) error { return nil },
		func(config storageConfig) gent.ToolHandler[*currentSearch] {
			bound = append(bound, config)
			return bindSearch(&searchConfig{Areas: config.Orders})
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
			saved, err := catalog.Encode([]ToolConfig{test.input.config})
			assert.Nil(t, saved)
			assert.EqualError(t, err, test.expected.message)
		})
	}
	raw := json.RawMessage(`{"readers":[{"tool":"read","scope":"local"}]}`)
	chain, err := catalog.Build([]*SavedTool{{"store", raw}})
	assert.Nil(t, chain)
	assert.EqualError(t, err,
		`toolchain: load tool "store" configuration: json: unknown field "scope"`)
	assert.Empty(t, bound)

	settings := storageConfig{
		Orders:  []string{"ABC"},
		Limits:  []map[string]int{{"west": 9007199254740993, "West": 1}},
		Readers: []*readConfig{{"read"}},
	}
	saved, err := catalog.Encode([]ToolConfig{settings})
	require.NoError(t, err)
	for range 2 {
		_, err = catalog.Build(saved)
		require.NoError(t, err)
	}
	assert.Equal(t, []storageConfig{settings, settings}, bound)
	bound[0].Orders[0] = "changed"
	bound[0].Limits[0]["west"] = 0
	bound[0].Readers[0].Tool = "other"
	assert.Equal(t, settings, bound[1])
}
