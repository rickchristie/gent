package gent

import "fmt"

// BatchReceipt identifies one complete batch and its inclusive event range in a run.
// Store it with the batch bytes if the database indexes batches by ID or event position.
type BatchReceipt struct {
	BatchId                  string
	FirstEventSequenceNumber uint64
	LastEventSequenceNumber  uint64
}

// Receipt returns the ID and event range of a complete batch, such as the one in Recorder.Save.
// Reading these fields does not encode the batch or compute its digest again.
func (batch *SaveBatch) Receipt() BatchReceipt {
	return BatchReceipt{
		BatchId:                  batch.BatchId,
		FirstEventSequenceNumber: batch.Events[0].EventSequenceNumber,
		LastEventSequenceNumber:  batch.Events[len(batch.Events)-1].EventSequenceNumber,
	}
}

// ApplyStoredBatch decodes one stored SaveBatch and applies it to the archive. If expected is
// present, its ID and both positions must match, even for a duplicate. With nil, the document,
// batch digest, run identity, and replay checks still apply. Only ApplyApplied changes the view.
// An application codec failure returns a nil result and a wrapped error.
func (view *RunView) ApplyStoredBatch(
	data []byte, expected *BatchReceipt, codecs *CodecRegistry,
) (*ApplyStateResult, error) {
	return codecs.applyStoredBatch(data, expected, view.replay, view.apply)
}

// ApplyStoredBatch decodes one stored SaveBatch and applies it to the recovery state. Use it
// for full replay or for the tail after a RunStateSnapshot. It checks expected, when supplied,
// even on a retry. An older receipt unknown to the state still requires proof from storage.
// Only ApplyApplied changes the state. An application codec failure returns a wrapped error.
func (state *RunState) ApplyStoredBatch(
	data []byte, expected *BatchReceipt, codecs *CodecRegistry,
) (*ApplyStateResult, error) {
	return codecs.applyStoredBatch(data, expected, state, state.apply)
}

func (codecs *CodecRegistry) applyStoredBatch(
	data []byte, expected *BatchReceipt, state *RunState,
	apply func(*SaveBatch, *BatchReceipt, *CodecRegistry) (*ApplyStateResult, error),
) (*ApplyStateResult, error) {
	decoder := valueDecoder{CodecRegistry: codecs, batchDocument: true, batchTarget: state}
	value, err := decoder.document(data)
	if err != nil {
		return decoder.batchFailure(err)
	}
	switch batch := value.(type) {
	case SaveBatch:
		return apply(&batch, expected, codecs)
	case *SaveBatch:
		if batch != nil {
			return apply(batch, expected, codecs)
		}
	}
	return invalidBatch("gent: expected a non-nil SaveBatch document"), nil
}

// Read the identity and cursor through the normal field decoder before decoding content.
// Only the immediate successor can use this target's text. Retries must verify their
// original receipts even if compaction has removed the referenced text.
func (decoder *valueDecoder) readBatchHeader(
	batch *SaveBatch, fields map[string]decodingValue, read func(string, decodingValue) error,
) error {
	state := decoder.batchTarget
	decoder.batchTarget = nil // A batch inside an application value is not the document root.
	for _, name := range [...]string{"RunId", "PreviousEventSequenceNumber", "SchemaVersion"} {
		if field, ok := fields[name]; ok {
			if err := read(name, field); err != nil {
				return err
			}
			delete(fields, name)
		}
	}
	if batch.RunId == state.RunId() && batch.SchemaVersion == RunSchemaVersion &&
		batch.PreviousEventSequenceNumber == state.LastAppliedEventSequenceNumber() {
		decoder.texts.resolving = true
		decoder.texts.loadPrefix = func() (map[string]string, error) {
			return state.textPrefix(decoder.CodecRegistry)
		}
	}
	return nil
}

func invalidBatch(detail string) *ApplyStateResult {
	return &ApplyStateResult{Status: ApplyInvalid, Reason: ApplyReasonInvalidData, Detail: detail}
}

func (decoder *valueDecoder) batchFailure(err error) (*ApplyStateResult, error) {
	if decoder.status == valueDecodeOperationFailed {
		return nil, fmt.Errorf("gent: decode SaveBatch: %w", err)
	}
	if reason := decoder.status.incompatibleReason(); reason != "" {
		return &ApplyStateResult{Status: ApplyIncompatible, Reason: reason, Detail: err.Error()}, nil
	}
	return invalidBatch(err.Error()), nil
}
