package gent

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The manifest came from the released writer. Check each declared name independently so a
// failure identifies the exact field that needs a historical reader. New bindings can coexist.
func TestReleasedWireDeclarations(t *testing.T) {
	const path = "../multiturntest/testdata/storage/v3-wire-identities.json"
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var baseline struct {
		Bindings []string
		Fields   map[string]map[string]string
	}
	require.NoError(t, json.Unmarshal(data, &baseline))
	full := func(name string) string { return strings.ReplaceAll(name, "@/", gentWirePrefix) }
	codecs := NewCodecRegistry()
	for _, name := range baseline.Bindings {
		binding, ok := codecs.lookupId(full(name))
		require.True(t, ok, name)
		assert.Equal(t, full(name), binding.id)
	}
	for name, fields := range baseline.Fields {
		binding, ok := codecs.lookupId(full(name))
		if !ok {
			// SavedError has an explicit error representation and no ordinary binding.
			require.Equal(t, "@/SavedError", name)
			binding.typ = reflect.TypeFor[SavedError]()
		}
		for name, typ := range fields {
			field, ok := binding.typ.FieldByName(name)
			require.True(t, ok, "%s.%s", binding.typ, name)
			assert.Equal(t, full(typ), codecs.declaredFieldType(field.Type),
				"%s.%s", binding.typ, name)
		}
	}
}

func TestApplicationBindingKeepsHistoricalAlias(t *testing.T) {
	type applicationRecord struct{ Label string }
	codecs := NewCodecRegistry()
	err := codecs.RegisterType(rawJSONAliasV3, 1, applicationRecord{})
	require.NoError(t, err)
	want := []applicationRecord{{Label: "An application used this name on Go 1.24."}}
	wire, err := codecs.Marshal(want)
	require.NoError(t, err)
	var got []applicationRecord
	require.NoError(t, codecs.Unmarshal(wire, &got))
	assert.Equal(t, want, got)
}
