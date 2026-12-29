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

// Check declarations independently of the reader. A field rename or type change can
// invalidate a receipt even when a same-version round trip still succeeds.
func TestFixedWireDeclarations(t *testing.T) {
	const path = "../multiturntest/testdata/storage/v6-wire-identities.json"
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
		if binding.typ == reflect.TypeFor[CallOptions]() {
			binding.typ = reflect.TypeFor[savedCallOptionsV1]()
		}
		for name, typ := range fields {
			field, ok := binding.typ.FieldByName(name)
			require.True(t, ok, "%s.%s", binding.typ, name)
			assert.Equal(t, full(typ), codecs.declaredFieldType(field.Type),
				"%s.%s", binding.typ, name)
		}
	}
}

// The Go type may be an alias on some toolchains. Only the canonical name is built in.
func TestRawJSONComponentIdentity(t *testing.T) {
	codecs := NewCodecRegistry()
	want := []json.RawMessage{json.RawMessage(` { "id": "item" } `)}
	component, err := codecs.Encode(want)
	require.NoError(t, err)
	var wire encodedContainer[EncodedValue]
	require.NoError(t, json.Unmarshal(component.Data, &wire))
	assert.Equal(t, "encoding/json/RawMessage", wire.Element)
	got, err := codecs.Decode(component)
	require.NoError(t, err)
	assert.Equal(t, want, got)
}

// An application could store sections as ordinary values before the renderer was removed.
// A reader must preserve the original wire identity, including the recursive field.
func TestReleasedSectionDocument(t *testing.T) {
	data, err := os.ReadFile("../multiturntest/testdata/storage/v6-section.json")
	require.NoError(t, err)
	codecs := NewCodecRegistry()
	var sections []savedSection
	require.NoError(t, codecs.Unmarshal(data, &sections))
	assert.Equal(t, []savedSection{{
		Name: "output", Content: "Accepted.",
		Children: []savedSection{{Name: "source", Content: "Policy A."}},
	}}, sections)
	encoded, err := codecs.Marshal(sections)
	require.NoError(t, err)
	assert.Equal(t, data, encoded)
}
