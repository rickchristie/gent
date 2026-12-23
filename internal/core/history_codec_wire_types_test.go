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
	const path = "../multiturntest/testdata/storage/wire-identities.json"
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
		if binding.typ == reflect.TypeFor[AttachmentRef]() {
			// These declarations describe the original v4 attachment layout.
			binding.typ = reflect.TypeFor[legacyAttachmentRef]()
		}
		for name, typ := range fields {
			field, ok := binding.typ.FieldByName(name)
			require.True(t, ok, "%s.%s", binding.typ, name)
			assert.Equal(t, full(typ), codecs.declaredFieldType(storedFieldType(binding.typ, field)),
				"%s.%s", binding.typ, name)
		}
	}
}

// Only a reader can use the Go alias. A new writer always uses the canonical name, and an
// application that registered the old spelling can still load its own independently typed data.
func TestRawJSONComponentReadAlias(t *testing.T) {
	type applicationRecord struct{ Label string }
	codecs := NewCodecRegistry()
	want := []json.RawMessage{json.RawMessage(` { "id": "old item" } `)}
	component, err := codecs.Encode(want)
	require.NoError(t, err)
	var wire encodedContainer[EncodedValue]
	require.NoError(t, json.Unmarshal(component.Data, &wire))
	require.Equal(t, rawJSONWireName, wire.Element)
	wire.Element = rawJSONReadAlias
	component.Data, err = json.Marshal(wire)
	require.NoError(t, err)
	got, err := codecs.Decode(component)
	require.NoError(t, err)
	assert.Equal(t, want, got)

	require.NoError(t, codecs.RegisterType(rawJSONReadAlias, 1, applicationRecord{}))
	records := []applicationRecord{{Label: "Registered application value"}}
	data, err := codecs.Marshal(records)
	require.NoError(t, err)
	var result []applicationRecord
	require.NoError(t, codecs.Unmarshal(data, &result))
	assert.Equal(t, records, result)
}
