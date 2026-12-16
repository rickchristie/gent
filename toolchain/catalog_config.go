package toolchain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"unicode/utf8"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/internal/jsonfields"
)

func decodeToolConfig[C gent.ToolConfig](raw json.RawMessage, config *C) error {
	if !utf8.Valid(raw) || !json.Valid(raw) || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return errors.New("expected one non-null UTF-8 JSON value")
	}
	// Check names before the typed decoder can merge two assignments to the same field.
	// DisallowUnknownFields alone accepts both "scope" and "Scope" for a single JSON tag.
	names := configNames{decoder: json.NewDecoder(bytes.NewReader(raw))}
	names.decoder.UseNumber()
	if err := names.check(reflect.TypeFor[C]()); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	decoder.DisallowUnknownFields()
	return decoder.Decode(config)
}

type configNames struct {
	decoder *json.Decoder
	fields  jsonfields.Resolver
}

// Follow the declared type through nested objects and lists. Maps can have distinct keys
// that differ only in case. Struct fields must use their exact JSON names.
func (n *configNames) check(typ reflect.Type) error {
	token, err := n.decoder.Token()
	if err != nil {
		return err
	}
	for typ != nil && typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	switch token {
	case json.Delim('{'):
		if err := n.object(typ); err != nil {
			return err
		}
	case json.Delim('['):
		var item reflect.Type
		if typ != nil && (typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array) {
			item = typ.Elem()
		}
		for n.decoder.More() {
			if err := n.check(item); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = n.decoder.Token()
	return err
}

func (n *configNames) object(typ reflect.Type) error {
	seen := make(map[string]bool)
	for n.decoder.More() {
		token, err := n.decoder.Token()
		if err != nil {
			return err
		}
		name := token.(string)
		if seen[name] {
			return fmt.Errorf("duplicate configuration field %q", name)
		}
		seen[name] = true
		var child reflect.Type
		switch {
		case typ != nil && typ.Kind() == reflect.Struct:
			field, ok := n.fields.DecodeField(typ, name)
			if !ok || field.Name != name {
				return fmt.Errorf("json: unknown field %q", name)
			}
			child = field.Type
		case typ != nil && typ.Kind() == reflect.Map:
			child = typ.Elem()
		}
		if err := n.check(child); err != nil {
			return err
		}
	}
	return nil
}
