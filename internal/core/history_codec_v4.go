package gent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
)

// A v4 run document has one local text dictionary. A batch can additionally refer to its
// accepted prefix. A RunStateSnapshot and a RunView always define every text body they use.
// The checksum covers the exact stored representation before decompression or type dispatch.
func v4Digest(data []byte) string {
	h := sha256.New()
	h.Write([]byte("gent-saved-document:4\n"))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

func (r *CodecRegistry) contentBodySize(tables, definitions int) (int, error) {
	const fields = len(`{"texts":,"tables":}`)
	limit, _ := r.expandedLimits()
	if definitions > limit-fields || tables > limit-fields-definitions {
		return 0, fmt.Errorf("gent: run document exceeds %d expanded bytes", limit)
	}
	return tables + definitions + fields, nil
}

func (r *CodecRegistry) contentDocument(tables []byte, texts map[string]string) ([]byte, error) {
	definitions, err := json.Marshal(texts)
	if err != nil {
		return nil, err
	}
	size, err := r.contentBodySize(len(tables), len(definitions))
	if err != nil {
		return nil, err
	}
	body := make([]byte, 0, size)
	body = append(body, `{"texts":`...)
	body = append(body, definitions...)
	body = append(body, `,"tables":`...)
	body = append(body, tables...)
	body = append(body, '}')
	return r.sealDocument(body), nil
}

func (r *CodecRegistry) sealDocument(body []byte) []byte {
	body = r.compressDocument(body)
	wire := make([]byte, 0, len(body)+documentEnvelopeSize)
	wire = append(wire, documentPrefix...)
	wire = append(wire, body...)
	wire = append(wire, `,"digest":"`...)
	wire = append(wire, v4Digest(body)...)
	return append(wire, '"', '}')
}

func (decoder *valueDecoder) documentV4(object savedJSONValue) (any, error) {
	envelope, err := tableObject(object, "formatVersion", "data", "digest")
	if err != nil {
		return nil, err
	}
	var checksum string
	if err := tableString(envelope["digest"], &checksum); err != nil {
		return nil, err
	}
	if checksum != v4Digest(envelope["data"].bytes()) {
		return nil, errors.New("gent: saved document digest mismatch")
	}
	data, err := decoder.documentData(envelope["data"])
	if err != nil {
		return nil, err
	}
	// Standalone components carry only typed tables. Run roots also need a text basis for
	// admission, receipt checks, and recovery. Validate each complete shape below.
	run := false
	if err := data.object(func(name string, _ savedJSONValue) error {
		if name == "texts" || name == "tables" {
			run = true
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if !run {
		if decoder.batchDocument {
			return nil, errors.New("gent: expected a SaveBatch document")
		}
		return decoder.readTypedTables(data)
	}
	body, err := tableObject(data, "texts", "tables")
	if err != nil {
		return nil, err
	}
	basis := &runTextBasis{local: make(map[string]string)}
	total := tableMeasure{}
	limit, _ := decoder.expandedLimits()
	if len(data.bytes()) > limit {
		return nil, fmt.Errorf("gent: run document exceeds %d expanded bytes", limit)
	}
	err = body["texts"].object(func(id string, raw savedJSONValue) error {
		if _, exists := basis.local[id]; exists {
			return fmt.Errorf("gent: duplicate run text %q", id)
		}
		size := tableMeasure{values: 1, bytes: len(raw.bytes())}
		if err := decoder.addExpansion(&total, size); err != nil {
			return err
		}
		var text string
		if err := tableString(raw, &text); err != nil {
			return err
		}
		if textID(text) != id {
			return fmt.Errorf("gent: run text digest mismatch for %q", id)
		}
		basis.local[id] = text
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Select the typed root before decoding. A complete archive must resolve its history before
	// its existing retained-projection validation runs. Only a batch can defer a prefix reference.
	reader := tableReader{registry: decoder.CodecRegistry}
	root, err := reader.read(body["tables"])
	if err != nil {
		return nil, err
	}
	value, err := root.envelope()
	if err != nil {
		return nil, err
	}
	name := value.Type
	if name == "pointer" {
		pointer, err := value.Data.container()
		if err != nil {
			return nil, err
		}
		name = pointer.Element
	}
	isBatch := name == gentWirePrefix+"SaveBatch"
	if decoder.batchDocument && !isBatch {
		// An application can bind *SaveBatch itself. Let the registry identify that document
		// or report its missing codec. A known archive or snapshot is a different root.
		if binding, ok := decoder.lookupId(name); ok {
			if binding.typ != reflect.TypeFor[*SaveBatch]() {
				return nil, fmt.Errorf("gent: expected a SaveBatch document, found %q", name)
			}
			isBatch = true
		}
	}
	decoder.texts = newRunTexts(basis)
	decoder.texts.reading = true
	decoder.texts.limit, _ = decoder.expandedLimits()
	decoder.texts.resolving = !isBatch
	decoder.documentRead = true
	result, err := decoder.decodedValue(value, 0)
	if err != nil {
		return nil, err
	}
	if len(decoder.texts.definitions) != len(basis.local) {
		return nil, errors.New("gent: run document contains an unused text definition")
	}
	// Only the IDs actually read from the prefix belong to the receipt. A local definition
	// stays local even if the same text also exists in the target's history.
	basis.prefix = nil
	basis.aliases = decoder.aliases
	switch v := result.(type) {
	case SaveBatch:
		v.texts = basis
		return v, nil
	case *SaveBatch:
		if v != nil {
			v.texts = basis
		}
	case *RunView, RunView, runStateData:
	default:
		return nil, fmt.Errorf("gent: invalid v4 run document root %T", result)
	}
	return result, nil
}
