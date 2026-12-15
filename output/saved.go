package output

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"unicode/utf8"

	"github.com/rickchristie/gent"
	core "github.com/rickchristie/gent/internal/core"
	"github.com/rickchristie/gent/schema"
)

// DecodeSavedJSON reads a worker's accepted json.RawMessage into T. It rejects unknown fields
// and preserves dynamic numbers as json.Number. A missing value returns an error. Use a pointer
// for T to receive a JSON null as nil without an error. No model or output validator runs.
func DecodeSavedJSON[T any](codecs *gent.CodecRegistry, outcome *gent.SavedOutcome) (T, error) {
	var zero T
	raw, err := gent.SavedOutputValue[json.RawMessage](codecs, outcome)
	if err != nil {
		return zero, err
	}
	// No schema is needed to check whether the destination is a supported Go output type.
	var shape schema.Schema
	if err := shape.CheckOutputType(reflect.TypeFor[T]()); err != nil {
		return zero, fmt.Errorf("output: decode saved JSON: %w", err)
	}
	return decodeSavedDocument[T](raw)
}

// DecodeSaved reads an accepted T or a worker's json.RawMessage as T. The processor supplies
// the return type. Its current constraints and custom validator do not run again.
func (o *JsonOutput[T]) DecodeSaved(codecs *gent.CodecRegistry, outcome *gent.SavedOutcome) (
	T, error,
) {
	return savedJSONValue[T](codecs, outcome)
}

// DecodeSaved reads an accepted T or a worker's json.RawMessage as T. The processor supplies
// the return type. Its current constraints and custom validator do not run again.
func (o *SchemaOutput[T]) DecodeSaved(codecs *gent.CodecRegistry, outcome *gent.SavedOutcome) (
	T, error,
) {
	return savedJSONValue[T](codecs, outcome)
}

func savedJSONValue[T any](codecs *gent.CodecRegistry, outcome *gent.SavedOutcome) (T, error) {
	value, err := core.DecodeSavedOutput(codecs, outcome)
	if err != nil {
		var zero T
		return zero, err
	}
	if raw, ok := value.(json.RawMessage); ok {
		return decodeSavedDocument[T](raw)
	}
	// A typed worker has already applied Go's JSON mappings. Re-encoding that value could
	// change it or invoke application methods again.
	return core.OutputAs[T](value)
}

func decodeSavedDocument[T any](raw json.RawMessage) (T, error) {
	var zero T
	if !utf8.Valid(raw) {
		return zero, errors.New("output: saved JSON must be valid UTF-8")
	}
	var document any
	if err := decodeJSON(bytes.NewReader(raw), &document); err != nil {
		return zero, fmt.Errorf("output: decode saved JSON: %w", err)
	}
	value, err := decodeJSONValue[T](bytes.NewReader(raw), document)
	if err != nil {
		return zero, fmt.Errorf("output: decode saved JSON as %s: %w", reflect.TypeFor[T](), err)
	}
	return value, nil
}
