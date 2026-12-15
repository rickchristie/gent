package output

import (
	"encoding/json"

	core "github.com/rickchristie/gent/internal/core"
)

// DynamicOutput implements gent.Output[any] for workers that load an optional output schema.
// Accepted values retain the same concrete types and saved identities as the typed processors.
type DynamicOutput = core.DynamicOutput

// NewDynamicOutput selects text for a nil document. Otherwise it compiles one self-contained
// JSON Schema and returns validated JSON as json.RawMessage. Empty or invalid documents fail
// construction. Reuse the processor across calls that share the same schema.
func NewDynamicOutput(document json.RawMessage) (*DynamicOutput, error) {
	if document == nil {
		return core.AdaptOutput(NewTextOutput()), nil
	}
	processor, err := NewSchemaOutputFromJSON[json.RawMessage](document)
	if err != nil {
		return nil, err
	}
	return core.AdaptOutput(processor), nil
}
