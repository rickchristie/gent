package gent

import (
	"encoding/json"
	"fmt"
	"reflect"
)

type valueEncodeStatus string

const (
	// valueEncodeInvalid means the value cannot form a valid saved representation.
	valueEncodeInvalid valueEncodeStatus = "invalid"

	// valueEncodeIncompatible means the current registry lacks a required type binding.
	valueEncodeIncompatible valueEncodeStatus = "incompatible"

	// valueEncodeOperationFailed means an application codec failed during encoding.
	valueEncodeOperationFailed valueEncodeStatus = "operation_failed"
)

// Encoding one batch has local status and cycle tracking. Framework codecs share them so a
// missing nested binding remains an explicit replay result. Registry use remains concurrent.
type valueEncoder struct {
	*CodecRegistry
	status       valueEncodeStatus
	visiting     map[any]bool
	strings      map[string]json.RawMessage
	buffers      map[string]json.RawMessage
	typeNames    map[reflect.Type]string
	declarations map[reflect.Type]string
	cloning      bool
	clone        *cloneBatchBases
	texts        *runTexts
	// Set only for display. A failed leaf can then keep its place in a readable typed record.
	inspection *inspectionErrors
	// Only an unresolved tail needs its checked receipt bytes for the following replay step.
	receipt []byte
}

type savedValueEncoder interface {
	encodeValue(*valueEncoder, any, int) (any, error)
}

// Build nested envelopes as Go values and serialize them together. Serializing each container
// separately makes encoding/json scan and copy the same descendant JSON at every ancestor. The
// component fields match EncodedValue; only scalar and application-codec leaves contain JSON.
// Storage tables consume this tree directly. Framework codecs keep their children in the tree.
type encodingValue struct {
	Type         string `json:"type"`
	DeclaredType string `json:"declaredType,omitempty"`
	Version      int    `json:"version"`
	Data         any    `json:"data,omitempty"`
}

func newValueEncoder(codecs *CodecRegistry) *valueEncoder {
	return &valueEncoder{CodecRegistry: codecs, status: valueEncodeInvalid,
		visiting: make(map[any]bool)}
}

func (encoder *valueEncoder) value(value any, depth int) (EncodedValue, error) {
	return encoder.valueExpected(value, depth, nil)
}

func (encoder *valueEncoder) valueExpected(
	value any, depth int, expected reflect.Type,
) (EncodedValue, error) {
	before := encoder.clone.overhead()
	start := encoder.inspection.count()
	result, err := encoder.encodeExpected(reflect.ValueOf(value), depth, expected)
	if err != nil {
		return EncodedValue{}, err
	}
	data, ready := result.Data.(json.RawMessage)
	if !ready {
		data, err = json.Marshal(result.Data)
		if err != nil {
			return EncodedValue{}, err
		}
	}
	wire := EncodedValue{Type: result.Type, DeclaredType: result.DeclaredType,
		Version: result.Version, Data: data}
	if encoder.inspection != nil {
		if encoder.inspection.count() != start {
			// Keep the partial key for inspection after sorting gives it a stable path.
			encoder.inspection.keys[&data[0]] = result
		}
		// A display diagnostic can exceed the stored component limit. Keep its neighbors.
		return wire, nil
	}
	size := len(data) - (encoder.clone.overhead() - before)
	return wire, encoder.checkEncodedSize(size)
}

func (encoder *valueEncoder) documentValue(value any) (encodingValue, error) {
	switch value.(type) {
	case SaveBatch, *SaveBatch:
		encoder.texts = newRunTexts(batchContentBasis(value))
		if len(encoder.texts.components) != 0 {
			switch batch := value.(type) {
			case *SaveBatch:
				projected, err := batch.withComponentRefs(encoder.CodecRegistry)
				if err != nil {
					return encodingValue{}, err
				}
				value = &projected
			case SaveBatch:
				projected, err := batch.withComponentRefs(encoder.CodecRegistry)
				if err != nil {
					return encodingValue{}, err
				}
				value = projected
			}
		}
	case RunView, *RunView, runStateData:
		encoder.texts = newRunTexts(&runContentBasis{})
	}
	if encoder.texts != nil {
		encoder.texts.limit, _ = encoder.expandedLimits()
	}
	return encoder.encode(reflect.ValueOf(value), 0)
}

func (encoder *valueEncoder) marshal(value any) ([]byte, error) {
	encoded, err := encoder.storageValue(value)
	if err != nil {
		return nil, err
	}
	data, err := encoder.marshalDocument(encoded)
	if err != nil {
		return nil, err
	}
	return data, encoder.checkEncodedSize(len(data))
}

// The receipt tree already owns the typed values and local text definitions. Give it to
// one writer only, so it can fill the final ID and release the tree before database I/O.
// Other writers encode independently. Digest verification always starts from the Go values.
func (encoder *valueEncoder) storageValue(value any) (encodingValue, error) {
	batch, ok := value.(*SaveBatch)
	if !ok {
		return encoder.documentValue(value)
	}
	saved, ok := encoder.pendingBatches.LoadAndDelete(batch)
	if !ok {
		return encoder.documentValue(batch)
	}
	receipt := saved.(batchEncoding)
	// Only the built-in pointer to the SaveBatch record enters pendingBatches. Preserve
	// the field's type, declaration and version. Storage limits and sealing still apply.
	pointer := receipt.Batch.Data.(encodedContainer[encodingValue])
	fields := pointer.Values[0].Data.(map[string]encodingValue)
	id := fields["BatchId"]
	data, err := json.Marshal(batch.BatchId)
	if err != nil {
		return encodingValue{}, err
	}
	id.Data = json.RawMessage(data)
	fields["BatchId"] = id
	encoder.texts = &runTexts{definitions: receipt.Texts}
	return receipt.Batch, nil
}

func (encoder *valueEncoder) encodeCodec(
	codec ValueCodec, value any, depth int,
) (any, error) {
	if framework, ok := codec.(savedValueEncoder); ok {
		return framework.encodeValue(encoder, value, depth)
	}
	data, err := codec.Encode(value)
	if err != nil {
		encoder.status = valueEncodeOperationFailed
		return nil, err
	}
	if !json.Valid(data) {
		encoder.status = valueEncodeOperationFailed
		return nil, fmt.Errorf("codec %s returned invalid JSON", codec.Type())
	}
	// Application codecs can reuse their buffer after this call. The saved value must own it.
	return append(json.RawMessage(nil), data...), nil
}
