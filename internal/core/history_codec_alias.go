package gent

import (
	"fmt"
	"reflect"
)

// An input can also occur as a concrete value in application events or metadata. Once
// decoded, that value loses the name covered by the receipt. Keep the aliases used here.
// Each writer has one binding per Go type. An older component inside a new checkpoint keeps
// its own bytes and does not select the binding for the surrounding batch.
func (r *valueDecoder) rememberBinding(value registeredValue) error {
	if original, ok := r.aliases[value.typ]; ok {
		if original.id != value.id {
			r.status = valueDecodeIncompatible
			return fmt.Errorf("gent: conflicting saved names %q and %q for %s",
				original.id, value.id, value.typ)
		}
		return nil
	}
	if r.aliases == nil {
		r.aliases = make(map[reflect.Type]codecIdentity)
	}
	r.aliases[value.typ] = codecIdentity{value.id, value.version}
	return nil
}

// Reconstruct a historical declaration from the field's own type information. Container
// headers name their types even for nil pointers and empty collections. An alias must match
// the exact field shape. In particular it cannot turn a pointer into a value or a slice.
func (r *valueDecoder) matchesAliasedField(typ reflect.Type, field decodingValue) bool {
	switch field.Type {
	case "pointer", "array", "slice", "map":
		container, err := field.Data.container()
		if err != nil {
			return false
		}
		if _, err := r.resolveType(container.Element); err != nil {
			return false
		}
		if field.Type == "map" {
			if _, err := r.resolveType(container.Key); err != nil {
				return false
			}
		}
	default:
		value, ok := r.lookupId(field.Type)
		if !ok || !value.hasAliases || r.rememberBinding(value) != nil {
			return false
		}
	}
	return len(r.aliases) > 0 && field.DeclaredType == r.fieldTypeName(typ, rawJSONWireName, r.aliases)
}

// Only a batch read from storage needs its original write names. Always check the supplied
// registry again. A clone can be verified with a different registry from the one that read it.
func (r *valueEncoder) useBatchBasis(basis *runTextBasis) error {
	r.texts = newRunTexts(basis)
	r.aliases = r.texts.aliases
	for typ, alias := range r.aliases {
		v, ok := r.lookupId(alias.id)
		if !ok || v.typ != typ || v.version != alias.version || v.codec != nil {
			r.status = valueEncodeIncompatible
			return fmt.Errorf("gent: missing batch codec %q version %d for %s",
				alias.id, alias.version, typ)
		}
	}
	return nil
}

func (r *valueEncoder) writeBinding(typ reflect.Type) (registeredValue, bool) {
	if alias, ok := r.aliases[typ]; ok {
		return r.lookupId(alias.id)
	}
	return r.lookupType(typ)
}
