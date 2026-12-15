package gent_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/output"
	"github.com/rickchristie/gent/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type policyInput struct {
	Query string `json:"query"`
}

type retiredInput struct {
	ID int `json:"id"`
}

func TestToolSpecInputCodecs(t *testing.T) {
	search := gent.DefineToolSpec[*policyInput]("search").
		InputCodec("policy.search", 2).
		InputCodecAlias("old/policyInput", 1).
		InputCodecAlias("first/search", 3).
		Description("Find a policy.").MustBuild()
	retired := gent.DefineToolSpec[retiredInput]("lookup").InputCodec("policy.lookup", 1).MustBuild()
	_, callable := any(search).(gent.Tool[*policyInput])
	assert.False(t, callable)
	lookup := func(_ context.Context, query *policyInput) (*gent.ToolExecutionResponse, error) {
		return capturedToolResponse(query.Query, nil)
	}
	bound := search.Bind(lookup)
	assert.Equal(t, "Find a policy.", bound.Description())
	type input struct {
		providers []gent.CodecProvider
		id        string
		version   int
	}
	type expected struct {
		id      string
		version int
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	loop := react.NewLoop(gent.DefaultModelId, output.NewTextOutput())
	chain := toolchain.New().RegisterTool(bound)
	searchChain := toolchain.NewSearch(toolchain.SearchHintDomainCategories).RegisterTool(bound)
	for _, test := range []testCase{
		{"no active tools", input{[]gent.CodecProvider{loop, search, retired}, "old/policyInput", 1},
			expected{"policy.search", 2}},
		{"repeated binding", input{[]gent.CodecProvider{search, chain, retired}, "first/search", 3},
			expected{"policy.search", 2}},
		{"registry", input{[]gent.CodecProvider{chain, retired}, "old/policyInput", 1},
			expected{"policy.search", 2}},
		{"search", input{[]gent.CodecProvider{searchChain, retired}, "policy.search", 2},
			expected{"policy.search", 2}},
	} {
		t.Run(test.name, func(t *testing.T) {
			registry, err := gent.NewConfiguredCodecRegistry(test.input.providers...)
			require.NoError(t, err)
			// Make independent readers and writers. An alias must never select the next write.
			earlier := gent.NewCodecRegistry()
			require.NoError(t, earlier.RegisterType(test.input.id, test.input.version, policyInput{}))
			writer := gent.NewCodecRegistry()
			require.NoError(t, writer.RegisterType(test.expected.id, test.expected.version, policyInput{}))
			for _, value := range []any{policyInput{"PTO"}, &policyInput{"PTO"}, (*policyInput)(nil),
				[]*policyInput{{"PTO"}, nil}} {
				wire, err := earlier.Encode(value)
				require.NoError(t, err)
				got, err := registry.Decode(wire)
				require.NoError(t, err)
				assert.Equal(t, value, got)
				resaved, err := registry.Encode(got)
				require.NoError(t, err)
				want, err := writer.Encode(value)
				require.NoError(t, err)
				assert.Equal(t, want, resaved)
			}
			encoded, err := registry.Encode(retiredInput{42})
			require.NoError(t, err)
			assert.Equal(t, "policy.lookup", encoded.Type)
			got, err := registry.Decode(encoded)
			require.NoError(t, err)
			assert.Equal(t, retiredInput{42}, got)
			assert.Nil(t, chain.GetToolSchema("lookup"))
		})
	}
}

func TestToolSpecCodecDeclarations(t *testing.T) {
	type input struct {
		builder *gent.ToolSpecBuilder[policyInput]
	}
	type expected struct{ message string }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	start := func() *gent.ToolSpecBuilder[policyInput] {
		return gent.DefineToolSpec[policyInput]("search")
	}
	for _, test := range []testCase{
		{"alias only", input{start().InputCodecAlias("old", 1)},
			expected{`tool "search" input: InputCodecAlias requires InputCodec`}},
		{"empty name", input{start().InputCodec("", 1)},
			expected{`tool "search" input: gent: invalid codec registration`}},
		{"invalid version", input{start().InputCodec("new", 0)},
			expected{`tool "search" input: gent: invalid codec registration`}},
		{"invalid alias version", input{start().InputCodec("new", 2).InputCodecAlias("old", -1)},
			expected{`tool "search" input: gent: invalid codec registration`}},
		{"reserved alias", input{start().InputCodec("new", 1).InputCodecAlias("*old", 1)},
			expected{`tool "search" input: gent: codec name "*old" is reserved`}},
		{"invalid UTF-8", input{start().InputCodec("new", 1).InputCodecAlias("\xff", 1)},
			expected{`tool "search" input: gent: codec name "\xff" is not valid UTF-8`}},
		{"same name", input{start().InputCodec("new", 2).InputCodecAlias("new", 1)},
			expected{`tool "search" input: duplicate input codec name "new"`}},
		{"duplicate alias", input{start().InputCodec("new", 1).
			InputCodecAlias("old", 1).InputCodecAlias("old", 1)},
			expected{`tool "search" input: duplicate input codec name "old"`}},
	} {
		t.Run(test.name, func(t *testing.T) {
			result, err := test.input.builder.Build()
			assert.Nil(t, result)
			assert.EqualError(t, err, test.expected.message)
		})
	}
}

type setupProvider func(*gent.CodecRegistry) error

func (register setupProvider) RegisterCodecs(registry *gent.CodecRegistry) error {
	return register(registry)
}

func TestConfiguredCodecRegistryFailure(t *testing.T) {
	failure := errors.New("read settings")
	var order []string
	provider := func(name string, err error) gent.CodecProvider {
		return setupProvider(func(*gent.CodecRegistry) error {
			order = append(order, name)
			return err
		})
	}
	registry, err := gent.NewConfiguredCodecRegistry(
		provider("loop", nil), provider("tools", failure), provider("extra", nil))
	assert.Nil(t, registry)
	assert.ErrorIs(t, err, failure)
	assert.EqualError(t, err,
		"gent: register codec provider 1 (gent_test.setupProvider): read settings")
	assert.Equal(t, []string{"loop", "tools"}, order)
}

func TestToolInputConflictLeavesBindingsIntact(t *testing.T) {
	type detail struct{ Count int }
	type request struct{ Detail detail }
	registry := gent.NewCodecRegistry()
	require.NoError(t, registry.RegisterType("used", 1, retiredInput{}))
	spec := gent.DefineToolSpec[request]("search").InputCodec("search", 1).
		InputCodecAlias("prior", 1).InputCodecAlias("used", 1).MustBuild()
	err := spec.RegisterCodecs(registry)
	assert.EqualError(t, err,
		`tool "search" input: gent: codec "used" already registered for gent_test.retiredInput version 1`)
	// All three names and the nested type are still free after the last alias conflicts.
	require.NoError(t, registry.RegisterType("prior", 1, detail{}))
	fixed := gent.DefineToolSpec[request]("search").InputCodec("search", 1).
		InputCodecAlias("legacy", 1).MustBuild()
	require.NoError(t, fixed.RegisterCodecs(registry))
	err = registry.RegisterType("legacy", 1, policyInput{})
	assert.EqualError(t, err, `gent: codec "legacy" already registered for gent_test.request`)
	other := gent.DefineToolSpec[request]("another").InputCodec("changed", 1).MustBuild()
	err = other.RegisterCodecs(registry)
	assert.EqualError(t, err,
		`tool "another" input: gent: type gent_test.request already registered as "search" version 1`)
	wire, err := registry.Encode(request{detail{7}})
	require.NoError(t, err)
	assert.Equal(t, "search", wire.Type)
	got, err := registry.Decode(wire)
	require.NoError(t, err)
	assert.Equal(t, request{detail{7}}, got)
}

func TestToolInputNestedDeclarations(t *testing.T) {
	type prior struct{ Query string }
	type oldForm struct {
		Key  prior
		List map[string][]*prior
	}
	type currentForm struct {
		Key  policyInput
		List map[string][]*policyInput
	}
	old := gent.NewCodecRegistry()
	require.NoError(t, old.RegisterType("old/query", 1, prior{}))
	require.NoError(t, old.RegisterType("form", 1, oldForm{}))
	spec := gent.DefineToolSpec[*policyInput]("search").InputCodec("search", 2).
		InputCodecAlias("old/query", 1).MustBuild()
	current, err := gent.NewConfiguredCodecRegistry(spec)
	require.NoError(t, err)
	require.NoError(t, current.RegisterType("form", 1, currentForm{}))
	submitted := oldForm{prior{"leave"}, map[string][]*prior{"open": {nil, {"holiday"}}}}
	want := currentForm{policyInput{"leave"}, map[string][]*policyInput{"open": {nil, {"holiday"}}}}
	document, err := old.Marshal(submitted)
	require.NoError(t, err)
	var got currentForm
	require.NoError(t, current.Unmarshal(document, &got))
	assert.Equal(t, want, got)
	// Only the name changes. A version the author did not declare remains incompatible.
	wrong := gent.NewCodecRegistry()
	require.NoError(t, wrong.RegisterType("old/query", 2, prior{}))
	wire, err := wrong.Encode(prior{"private"})
	require.NoError(t, err)
	value, err := current.Decode(wire)
	assert.Nil(t, value)
	assert.EqualError(t, err, "gent: unsupported old/query version 2")
}

func TestToolInputMixedNames(t *testing.T) {
	// Distinct historical types in the same document cannot share a single receipt identity.
	type first struct{ Query string }
	type second struct{ Query string }
	before := gent.NewCodecRegistry()
	require.NoError(t, before.RegisterType("old", 1, first{}))
	require.NoError(t, before.RegisterType("new", 2, second{}))
	document, err := before.Marshal([]any{first{"first"}, second{"second"}})
	require.NoError(t, err)
	spec := gent.DefineToolSpec[policyInput]("search").InputCodec("new", 2).
		InputCodecAlias("old", 1).MustBuild()
	after, err := gent.NewConfiguredCodecRegistry(spec)
	require.NoError(t, err)
	dst := []any{"unchanged"}
	err = after.Unmarshal(document, &dst)
	assert.EqualError(t, err,
		`gent: conflicting saved names "old" and "new" for gent_test.policyInput`)
	assert.Equal(t, []any{"unchanged"}, dst)
}

func TestToolInputSharedRegistry(t *testing.T) {
	spec := gent.DefineToolSpec[policyInput]("search").InputCodec("search", 2).
		InputCodecAlias("prior", 1).MustBuild()
	registry, err := gent.NewConfiguredCodecRegistry(spec)
	require.NoError(t, err)
	old := gent.NewCodecRegistry()
	require.NoError(t, old.RegisterType("prior", 1, policyInput{}))
	query := policyInput{"leave"}
	saved, err := old.Encode(query)
	require.NoError(t, err)
	current, err := registry.Encode(query)
	require.NoError(t, err)
	var group sync.WaitGroup
	for range 8 {
		group.Add(1)
		go func() {
			defer group.Done()
			for range 10 {
				assert.NoError(t, spec.RegisterCodecs(registry))
				decoded, err := registry.Decode(saved)
				assert.NoError(t, err)
				assert.Equal(t, query, decoded)
				encoded, err := registry.Encode(decoded)
				assert.NoError(t, err)
				assert.Equal(t, current, encoded)
			}
		}()
	}
	group.Wait()
}
