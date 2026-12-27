package gent

import (
	"encoding/json"
	"fmt"
	"reflect"
)

// Each occurrence of a batch has its own receipt basis. Two copies of the same BatchId can
// arrive expanded or detached. Keep the immutable basis beside the portable clone operation.
// Its local index travels with the occurrence, even if the codec changes map or field order.
// Storage writers and readers never use these indices.
type cloneBatchBases struct {
	bases []*runContentBasis
	bytes int
}

func (r *valueEncoder) saveCloneBasis(fields map[string]encodingValue, value reflect.Value) error {
	if !r.cloning {
		return nil
	}
	basis := value.Interface().(SaveBatch).texts
	if basis == nil {
		return nil
	}
	// Most portable copies hold only scalar or application data. Allocate the table on the
	// first batch with a basis so those copies have no extra allocation.
	if r.clone == nil {
		r.clone = &cloneBatchBases{}
	}
	clone := r.clone
	field := encodingValue{Type: "/int", Version: 1, Data: len(clone.bases)}
	clone.bases = append(clone.bases, basis)
	fields["texts"] = field
	if r.limits.MaxEncodedBytes > 0 {
		// Use the actual envelope size. Adding a member to the nonempty record replaces the
		// two braces around this single field with one comma.
		member, err := json.Marshal(map[string]encodingValue{"texts": field})
		if err != nil {
			return err
		}
		clone.bytes += len(member) - 1
	}
	return nil
}

func (clone *cloneBatchBases) overhead() int {
	if clone == nil {
		return 0
	}
	return clone.bytes
}

func (clone *cloneBatchBases) restore(batch *SaveBatch, fields map[string]decodingValue) error {
	field, ok := fields["texts"]
	if !ok {
		return nil
	}
	var index int
	if err := field.Data.integer(&index); err != nil {
		return err
	}
	if index < 0 || index >= len(clone.bases) {
		return fmt.Errorf("gent: invalid cloned batch basis %d", index)
	}
	batch.texts = clone.bases[index]
	return nil
}
