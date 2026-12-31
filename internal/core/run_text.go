package gent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
)

// Each occurrence keeps its own message, role, and concrete part type. Only the immutable
// string body is shared. A compact worker remembers bodies it can recover at its current cursor.
type runTextRef struct {
	id      string
	pointer bool
}

func (*runTextRef) isContentPart() {}

func (ref *runTextRef) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		TextID string `json:"textId"`
	}{ref.id})
}

// The bracket prefix cannot collide with an application codec name.
const textValueTag = "[run-text]"
const textPointerTag = "[run-text-pointer]"

type runContentBasis struct {
	// Component references belong to the same immutable batch receipt as text references.
	components map[checkpointSlot]bool
	// A live batch borrows an immutable index of its accepted prefix. A decoded batch owns the
	// definitions from its document and can verify its receipt before obtaining that prefix.
	prefix   map[string]string
	local    map[string]string
	external map[string]bool
	missing  bool
}

func batchContentBasis(value any) *runContentBasis {
	switch batch := value.(type) {
	case SaveBatch:
		return batch.texts
	case *SaveBatch:
		if batch != nil {
			return batch.texts
		}
	}
	return nil
}

type runTexts struct {
	*runContentBasis
	definitions map[string]string
	loadPrefix  func() (map[string]string, error)
	resolving   bool
	reading     bool
	collect     bool
	reused      map[string]bool
	limit       int
	expanded    int
}

func textID(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func newRunTexts(basis *runContentBasis) *runTexts {
	if basis == nil {
		basis = &runContentBasis{}
	}
	return &runTexts{runContentBasis: basis, definitions: make(map[string]string)}
}

func (texts *runTexts) define(text string) (string, error) {
	if err := validateWireText(text, "string value"); err != nil {
		return "", err
	}
	if err := texts.charge(len(text)); err != nil {
		return "", err
	}
	id := textID(text)
	if texts.external[id] {
		return id, nil
	}
	if old, ok := texts.prefix[id]; ok {
		if text != old {
			return "", fmt.Errorf("gent: conflicting run text %q", id)
		}
		if texts.reused == nil {
			texts.reused = make(map[string]bool)
		}
		texts.reused[id] = true
		return id, nil
	}
	texts.definitions[id] = text
	return id, nil
}

func (texts *runTexts) resolve(id string) (string, error) {
	value, ok := texts.local[id]
	if ok {
		texts.definitions[id] = value
	} else {
		// Stored replay resolves earlier text on its first use. Locally complete batches
		// never index the retained history. Keep the original receipt's external IDs.
		if texts.loadPrefix != nil {
			prefix, err := texts.loadPrefix()
			if err != nil {
				return "", err
			}
			texts.loadPrefix = nil
			texts.prefix = prefix
			texts.external = make(map[string]bool)
		}
		value, ok = texts.prefix[id]
		if ok && texts.external != nil {
			texts.external[id] = true
		}
	}
	if !ok {
		return "", fmt.Errorf("gent: missing run text %q at this savepoint", id)
	}
	return value, texts.charge(len(value))
}

func (texts *runTexts) charge(size int) error {
	if texts.limit > 0 && size > texts.limit-texts.expanded {
		return fmt.Errorf("gent: expanded run text exceeds %d bytes", texts.limit)
	}
	texts.expanded += size
	return nil
}

func validContentID(id string) bool {
	if len(id) != sha256.Size*2 {
		return false
	}
	for _, c := range id {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func (texts *runTexts) keepRef(id string) error {
	if !validContentID(id) {
		return fmt.Errorf("gent: invalid run text ID %q", id)
	}
	if value, ok := texts.local[id]; ok {
		texts.definitions[id] = value
		return texts.charge(len(value))
	}
	return nil
}

func (state *RunState) readBatch(
	batch *SaveBatch, expected *BatchReceipt, codecs *CodecRegistry,
) (*SaveBatch, *ApplyStateResult, error) {
	batch, result, err := state.readBatchText(batch, expected, codecs)
	if result != nil || err != nil {
		return batch, result, err
	}
	batch, err = state.resolveComponents(batch, codecs)
	if err != nil {
		return nil, invalidBatch(err.Error()), nil
	}
	return batch, nil, nil
}

// A locally complete batch needs no second projection. For a detached tail, reconstruct the
// text in a separate value. A missing reference must leave the replay target and batch intact.
func (state *RunState) readBatchText(
	batch *SaveBatch, expected *BatchReceipt, codecs *CodecRegistry,
) (*SaveBatch, *ApplyStateResult, error) {
	encoder := newValueEncoder(codecs)
	result, err := state.checkBatch(batch, expected, encoder)
	if result != nil || err != nil || encoder.receipt == nil {
		return batch, result, err
	}
	prefix, err := state.textPrefix(codecs)
	if err != nil {
		return nil, invalidBatch(err.Error()), nil
	}
	// Reuse the bytes just verified by checkBatch. A second encode could run an application
	// codec twice. A limit on stored bytes must never apply to a temporary expanded batch.
	payload, err := indexSavedJSON(encoder.receipt)
	if err != nil {
		return nil, invalidBatch(err.Error()), nil
	}
	fields, err := tableObject(payload, "Batch", "Texts")
	if err != nil {
		return nil, invalidBatch(err.Error()), nil
	}
	value, err := fields["Batch"].envelope()
	if err != nil {
		return nil, invalidBatch(err.Error()), nil
	}
	decoder := valueDecoder{CodecRegistry: codecs, documentRead: true}
	decoder.texts = newRunTexts(&runContentBasis{local: encoder.texts.definitions, prefix: prefix})
	decoder.texts.resolving, decoder.texts.reading = true, true
	decoder.texts.limit, _ = codecs.expandedLimits()
	resolved, err := decoder.decodedValue(value, 0)
	if err != nil {
		result, err := decoder.batchFailure(err)
		return nil, result, err
	}
	owned := resolved.(*SaveBatch)
	owned.BatchId = batch.BatchId // The receipt preimage clears this field.
	return owned, nil, nil
}

func (encoder *valueEncoder) textPart(v reflect.Value, depth int) (encodingValue, error) {
	var body string
	var pointer bool
	if ref, ok := v.Interface().(*runTextRef); ok {
		if err := encoder.texts.keepRef(ref.id); err != nil {
			return encodingValue{}, err
		}
		return encoded(textTag(ref.pointer), ref.id)
	}
	switch part := v.Interface().(type) {
	case TextContent:
		body = part.Text
	case *TextContent:
		body, pointer = part.Text, true
	default:
		return encodingValue{}, errors.New("gent: invalid run text part")
	}
	id, err := encoder.texts.define(body)
	if err != nil {
		return encodingValue{}, err
	}
	return encoded(textTag(pointer), id)
}

func textTag(pointer bool) string {
	if pointer {
		return textPointerTag
	}
	return textValueTag
}

// Only reuse text that a worker with this RunStateSnapshot can supply. If compaction
// discarded the last retained occurrence, a later batch must define the body again even
// when the full archive still has it. Otherwise the two replay paths would disagree.
func (state *RunState) textPrefix(codecs *CodecRegistry) (map[string]string, error) {
	if state == nil {
		return nil, nil
	}
	texts := newRunTexts(&runContentBasis{})
	texts.collect = true
	state.data.visitRetainedParts(func(part ContentPart) {
		var body string
		switch p := part.(type) {
		case TextContent:
			body = p.Text
		case *TextContent:
			body = p.Text
		default:
			return
		}
		texts.definitions[textID(body)] = body
	})
	// A task or pending operation can outlive its original history entry. Inspect only typed
	// Gent fields in these envelopes. Application codec data and attachments stay opaque.
	if checkpoint := state.data.Checkpoint; checkpoint != nil {
		for _, saved := range checkpoint.Contexts {
			if _, err := texts.component(saved.Task, codecs); err != nil {
				return nil, err
			}
			for _, value := range saved.State {
				if _, err := texts.component(value, codecs); err != nil {
					return nil, err
				}
			}
			for _, extension := range saved.Extensions {
				if _, err := texts.component(extension.Value, codecs); err != nil {
					return nil, err
				}
			}
		}
	}
	if last := state.data.LastOutcome; last != nil && last.Value != nil {
		if _, err := texts.component(*last.Value, codecs); err != nil {
			return nil, err
		}
	}
	return texts.definitions, nil
}
