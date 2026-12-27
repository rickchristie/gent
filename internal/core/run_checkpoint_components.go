package gent

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
)

// A real checkpoint value must have a positive version. Only a batch can use this version-zero
// envelope. An application is free to use any JSON shape, including one that looks like a ref.
const checkpointRefTag = "[checkpoint-ref]"

// Small counters and empty LoopData cost less inline than a SHA-256 reference and its envelope.
const minCheckpointRefBytes = 128

// Named state and bound components have independent namespaces, even with the same name.
type checkpointSlot struct {
	name      string
	extension bool
}

func (ctx *ContextCheckpoint) components(yield func(checkpointSlot, SavedCheckpointState) bool) {
	for name, value := range ctx.State {
		if !yield(checkpointSlot{name: name}, SavedCheckpointState{Value: value}) {
			return
		}
	}
	for name, saved := range ctx.Extensions {
		if !yield(checkpointSlot{name: name, extension: true}, saved) {
			return
		}
	}
}

func (slot checkpointSlot) get(ctx *ContextCheckpoint) SavedCheckpointState {
	if slot.extension {
		return ctx.Extensions[slot.name]
	}
	return SavedCheckpointState{Value: ctx.State[slot.name]}
}

func (slot checkpointSlot) set(ctx *ContextCheckpoint, value EncodedValue) {
	if slot.extension {
		saved := ctx.Extensions[slot.name]
		saved.Value = value
		ctx.Extensions[slot.name] = saved
		return
	}
	ctx.State[slot.name] = value
}

func sameComponent(a, b SavedCheckpointState) bool {
	return a.Type == b.Type && a.Version == b.Version && a.Value.Type == b.Value.Type &&
		a.Value.DeclaredType == b.Value.DeclaredType && a.Value.Version == b.Value.Version &&
		bytes.Equal(a.Value.Data, b.Value.Data)
}

// Decide once, against the accepted checkpoint. Keep only slot names with a live batch. Its
// digest and any later serialization must use the same decision, even after the run advances.
func (r *CodecRegistry) repeatedComponents(previous, current *Checkpoint) map[checkpointSlot]bool {
	if previous == nil || current == nil || len(current.Contexts) != 1 {
		return nil
	}
	before, after := &previous.Contexts[0], &current.Contexts[0]
	if before.ContextId != after.ContextId {
		return nil
	}
	var reused map[checkpointSlot]bool
	for slot, saved := range after.components {
		if len(saved.Value.Data) < minCheckpointRefBytes || !sameComponent(saved, slot.get(before)) {
			continue
		}
		if reused == nil {
			if r.hasCustomCheckpointEncoding() {
				return nil
			}
			reused = make(map[checkpointSlot]bool)
		}
		reused[slot] = true
	}
	return reused
}

// A codec for a containing object must receive its original fields. These are the containers
// for which an application can replace Gent's encoding. Gent owns the record types themselves.
func (r *CodecRegistry) hasCustomCheckpointEncoding() bool {
	for _, typ := range [...]reflect.Type{
		reflect.TypeFor[*SaveBatch](), reflect.TypeFor[*Checkpoint](),
		reflect.TypeFor[[]ContextCheckpoint](), reflect.TypeFor[map[string]EncodedValue](),
		reflect.TypeFor[map[string]SavedCheckpointState](),
	} {
		if binding, ok := r.lookupType(typ); ok && binding.codec != nil {
			return true
		}
	}
	return false
}

// A reader without an application binding can see nested Gent text IDs where the writer
// sees expanded strings. Hash the same wire form in both cases. Use a separate dictionary
// because the reference itself must not add definitions to this batch. Opaque JSON stays
// byte-for-byte intact. Hash it separately from the header to avoid a second large buffer.
func (slot checkpointSlot) reference(
	codecs *CodecRegistry, id string, saved SavedCheckpointState,
) (EncodedValue, error) {
	value, err := newRunTexts(nil).component(saved.Value, codecs)
	if err != nil {
		return EncodedValue{}, err
	}
	header, err := json.Marshal([]any{id, slot.name, slot.extension, saved.Type, saved.Version,
		value.Type, value.DeclaredType, value.Version})
	if err != nil {
		return EncodedValue{}, err
	}
	h := sha256.New()
	h.Write(header)
	h.Write(value.Data)
	data := make(json.RawMessage, 2+sha256.Size*2)
	data[0], data[len(data)-1] = '"', '"'
	hex.Encode(data[1:], h.Sum(nil))
	return EncodedValue{Type: checkpointRefTag, Data: data}, nil
}

// Only the two maps can change. The recorder and accepted state retain complete read-only
// values. A detached batch also keeps its original receipt if Apply rejects it.
func copyComponentMaps(point *Checkpoint) *Checkpoint {
	copy := *point
	copy.Contexts = []ContextCheckpoint{point.Contexts[0]}
	ctx := &copy.Contexts[0]
	ctx.State = maps.Clone(ctx.State)
	ctx.Extensions = maps.Clone(ctx.Extensions)
	return &copy
}

func (batch SaveBatch) withComponentRefs(codecs *CodecRegistry) (SaveBatch, error) {
	if batch.Checkpoint == nil || len(batch.Checkpoint.Contexts) != 1 {
		return batch, nil
	}
	if err := codecs.checkComponentLimits(&batch.Checkpoint.Contexts[0]); err != nil {
		return SaveBatch{}, err
	}
	batch.Checkpoint = copyComponentMaps(batch.Checkpoint)
	ctx := &batch.Checkpoint.Contexts[0]
	for slot := range batch.texts.components {
		saved := slot.get(ctx)
		if saved.Value.Version < 1 {
			return SaveBatch{}, fmt.Errorf("gent: missing checkpoint component %q", slot.name)
		}
		// Hash the actual bytes on each encode. A changed clone must fail receipt verification.
		ref, err := slot.reference(codecs, ctx.ContextId, saved)
		if err != nil {
			return SaveBatch{}, err
		}
		slot.set(ctx, ref)
	}
	return batch, nil
}

// Resolve only after checking the receipt and cursor. An exact duplicate can predate the
// current checkpoint. An immediate successor can only reuse the same slot once, so there is
// no chain to follow, no earlier archive lookup and no extra copy of the immutable payload.
func (state *RunState) resolveComponents(
	batch *SaveBatch, codecs *CodecRegistry,
) (*SaveBatch, error) {
	if batch.Checkpoint == nil || len(batch.Checkpoint.Contexts) != 1 {
		return batch, nil
	}
	ctx := &batch.Checkpoint.Contexts[0]
	previous := state.data.Checkpoint
	resolved := batch
	for slot, saved := range ctx.components {
		live := batch.texts != nil && batch.texts.components[slot]
		if !live && (saved.Value.Type != checkpointRefTag || saved.Value.Version != 0) {
			continue
		}
		if previous == nil || len(previous.Contexts) != 1 ||
			previous.Contexts[0].ContextId != ctx.ContextId {
			return nil, fmt.Errorf("gent: missing prior checkpoint for component %q", slot.name)
		}
		old := slot.get(&previous.Contexts[0])
		if err := slot.verify(codecs, ctx.ContextId, saved, old, live); err != nil {
			return nil, err
		}
		if live {
			continue
		}
		if resolved == batch {
			copy := *batch
			copy.Checkpoint = copyComponentMaps(batch.Checkpoint)
			resolved = &copy
		}
		slot.set(&resolved.Checkpoint.Contexts[0], old.Value)
	}
	if resolved != batch {
		if err := codecs.checkComponentLimits(&resolved.Checkpoint.Contexts[0]); err != nil {
			return nil, err
		}
	}
	return resolved, nil
}

func (slot checkpointSlot) verify(
	codecs *CodecRegistry, id string, saved, expected SavedCheckpointState, live bool,
) error {
	if expected.Value.Version < 1 || expected.Type != saved.Type || expected.Version != saved.Version {
		return fmt.Errorf("gent: missing or incompatible checkpoint component %q", slot.name)
	}
	if !live {
		ref, err := slot.reference(codecs, id, expected)
		if err != nil {
			return err
		}
		expected.Value = ref
	}
	if !sameComponent(saved, expected) {
		return fmt.Errorf("gent: checkpoint component %q does not match its prefix", slot.name)
	}
	return nil
}

// A series of small batches must not build an unbounded checkpoint by adding one large value
// at a time. Count both inline and reused bodies. A JSON value needs at least one byte, so
// normal checkpoints need no extra JSON traversal to prove that they fit the value limit.
func (r *CodecRegistry) checkComponentLimits(ctx *ContextCheckpoint) error {
	maxBytes, maxValues := r.expandedLimits()
	size := 0
	for _, saved := range ctx.components {
		if len(saved.Value.Data) > maxBytes-size {
			return fmt.Errorf("gent: expanded value exceeds %d bytes", maxBytes)
		}
		size += len(saved.Value.Data)
	}
	if size <= maxValues {
		return nil
	}
	var total tableMeasure
	for _, saved := range ctx.components {
		raw, err := indexSavedJSON(saved.Value.Data)
		if err != nil {
			return err
		}
		measure, err := r.measureLiteral(raw, 0)
		if err != nil {
			return err
		}
		if err := r.addExpansion(&total, measure); err != nil {
			return err
		}
	}
	return nil
}
