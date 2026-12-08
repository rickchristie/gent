package gent

import (
	"reflect"
	"strings"
)

// Go can define json.RawMessage as an alias. Its wire name must survive a toolchain upgrade.
const rawJSONWireName = "encoding/json/RawMessage"

// Released v4 writers kept opaque checkpoint components from imported runs. Such a component
// can name json.RawMessage by its Go alias. New components always use rawJSONWireName.
const rawJSONReadAlias = "encoding/json/jsontext/Value"

// These names describe values or types without a registry binding. Reject them before changing
// either map: a collision can make accepted state unreadable or change an unrelated container's
// type. Reserve the full derived-type prefixes, including names with incomplete syntax. Keep this
// rule aligned with decodeExpected and resolveTypeAtDepth when adding a wire tag or type form.
func reservedCodecName(id string) bool {
	switch id {
	case "bytes", "nil", "pointer", "slice", "array", "map", "time", "error", "encoded-value",
		"raw-json-bytes", "raw-json-nil", "any", "content", "error-interface":
		return true
	}
	return strings.HasPrefix(id, "*") || strings.HasPrefix(id, "[") || strings.HasPrefix(id, "map:")
}

// Framework wire names belong to the public API. Moving its implementation must not expose an
// internal package path or change the meaning of saved type identities.
func valueTypeId(typ reflect.Type) string {
	if id, ok := builtinWireNames[typ]; ok {
		return id
	}
	// These types have stable field declarations but use special value representations.
	switch typ {
	case reflect.TypeFor[ContentPart]():
		return gentWirePrefix + "ContentPart"
	case reflect.TypeFor[SavedError]():
		return gentWirePrefix + "SavedError"
	}
	// Preserve the wire name for an additional type registered from the core package.
	if typ.PkgPath() == "github.com/rickchristie/gent/internal/core" {
		return gentWirePrefix + typ.Name()
	}
	return typ.PkgPath() + "/" + typ.Name()
}
