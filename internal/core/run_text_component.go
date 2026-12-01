package gent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
)

const textContentWireID = "github.com/rickchristie/gent/TextContent"

// Component envelopes occur inside checkpoints, tool diagnostics, and LoopData. Work on typed
// Gent fields only. Running an application codec here could change earlier evidence. Copy the
// ranges between replaced literals verbatim, including every opaque application payload.
func (texts *runTexts) component(value EncodedValue, codecs *CodecRegistry) (EncodedValue, error) {
	if value.Type != textContentWireID && !bytes.Contains(value.Data, []byte(textContentWireID)) {
		return value, nil
	}
	raw, err := indexSavedJSON(value.Data)
	if err != nil {
		return value, err
	}
	edit := componentTextEdit{texts: texts, codecs: codecs, source: value.Data}
	if err := edit.data(value.Type, raw, 0); err != nil {
		return value, err
	}
	if edit.cursor != 0 {
		value.Data = append(edit.output, value.Data[edit.cursor:]...)
	}
	return value, nil
}

type componentTextEdit struct {
	texts  *runTexts
	codecs *CodecRegistry
	source []byte
	output []byte
	cursor int
}

func (edit *componentTextEdit) envelope(raw savedJSONValue, depth int) error {
	value, err := raw.envelope()
	if err != nil {
		return err
	}
	return edit.data(value.Type, value.Data, depth+1)
}

func (edit *componentTextEdit) data(name string, raw savedJSONValue, depth int) error {
	if depth > maxTableDepth {
		return fmt.Errorf("gent: saved component nesting exceeds %d", maxTableDepth)
	}
	switch name {
	case textContentWireID:
		return raw.object(func(field string, envelope savedJSONValue) error {
			if field != "Text" {
				return nil
			}
			value, err := envelope.envelope()
			if err != nil || value.Type != "/string" || value.Version != 1 {
				return err
			}
			return edit.text(value.Data)
		})
	case "encoded-value":
		return edit.envelope(raw, depth)
	case "array", "pointer", "map", "slice":
		return raw.object(func(field string, data savedJSONValue) error {
			switch field {
			case "values":
				return data.array(func(v savedJSONValue) error { return edit.envelope(v, depth) })
			case "items":
				return data.array(func(item savedJSONValue) error {
					return item.object(func(_ string, v savedJSONValue) error { return edit.envelope(v, depth) })
				})
			}
			return nil
		})
	}
	binding, ok := edit.codecs.lookupId(name)
	if !ok {
		return nil
	}
	if binding.codec != nil {
		if _, framework := binding.codec.(registryBoundCodec); !framework {
			return nil
		}
		if binding.typ == reflect.TypeFor[StreamChunk]() {
			return raw.object(func(field string, v savedJSONValue) error {
				if field == "content" {
					return edit.envelope(v, depth)
				}
				return nil
			})
		}
		return edit.envelope(raw, depth)
	}
	switch binding.typ.Kind() {
	case reflect.Struct:
		return raw.object(func(_ string, v savedJSONValue) error { return edit.envelope(v, depth) })
	case reflect.Map, reflect.Pointer, reflect.Array, reflect.Slice:
		return edit.envelope(raw, depth)
	}
	return nil
}

func (edit *componentTextEdit) text(raw savedJSONValue) error {
	var replacement []byte
	if raw.kind() == '{' {
		fields, err := tableObject(raw, "textId")
		if err != nil {
			return err
		}
		var id string
		if err := tableString(fields["textId"], &id); err != nil {
			return err
		}
		if !validContentID(id) {
			return fmt.Errorf("gent: invalid run text ID %q", id)
		}
		if edit.texts.reading && !edit.texts.resolving {
			if _, ok := edit.texts.local[id]; !ok {
				edit.texts.missing = true
				return nil
			}
		} else if !edit.texts.resolving {
			return edit.texts.keepRef(id)
		}
		body, err := edit.texts.resolve(id)
		if err != nil {
			return err
		}
		replacement, err = json.Marshal(body)
		if err != nil {
			return err
		}
	} else {
		if edit.texts.resolving || edit.texts.reading {
			return nil
		}
		var text string
		if err := tableString(raw, &text); err != nil {
			return err
		}
		if edit.texts.collect {
			edit.texts.definitions[textID(text)] = text
			return nil
		}
		original, err := json.Marshal(text)
		if err != nil || !bytes.Equal(original, raw.bytes()) {
			return err
		}
		id, err := edit.texts.define(text)
		if err != nil {
			return err
		}
		replacement = []byte(`{"textId":"` + id + `"}`)
	}
	edit.output = append(edit.output, edit.source[edit.cursor:raw.start]...)
	edit.output = append(edit.output, replacement...)
	edit.cursor = raw.end
	return nil
}
