package genttest

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/rickchristie/gent"
)

// ReplayFault selects a stored row or reader condition to exercise through ApplyStoredBatch.
type ReplayFault string

const (
	// UnknownCodec removes the application's value binding from the reader.
	UnknownCodec ReplayFault = "unknown_codec"
	// NewerRunSchema uses a valid document with a future run schema.
	NewerRunSchema ReplayFault = "newer_run_schema"
	// UnsupportedFormat uses a future storage envelope version.
	UnsupportedFormat ReplayFault = "unsupported_format"
	// UnsupportedCheckpoint uses a future checkpoint schema and a valid batch digest.
	UnsupportedCheckpoint ReplayFault = "unsupported_checkpoint"
	// WrongRun supplies a genuine batch from another conversation.
	WrongRun ReplayFault = "wrong_run"
	// ReceiptIDMismatch changes the database's batch ID.
	ReceiptIDMismatch ReplayFault = "receipt_id_mismatch"
	// ReceiptStartMismatch changes the database's first event number.
	ReceiptStartMismatch ReplayFault = "receipt_start_mismatch"
	// ReceiptEndMismatch changes the database's last event number.
	ReceiptEndMismatch ReplayFault = "receipt_end_mismatch"
	// Gap omits a batch between the prefix and the candidate.
	Gap ReplayFault = "gap"
	// Overlap supplies a different verified batch spanning the prefix cursor.
	Overlap ReplayFault = "overlap"
	// DamagedJSON truncates the stored JSON document.
	DamagedJSON ReplayFault = "damaged_json"
	// DamagedDigest changes the inner receipt and keeps the outer document valid.
	DamagedDigest ReplayFault = "damaged_digest"
	// DecodeError makes the application codec fail when decoding the candidate.
	DecodeError ReplayFault = "decode_error"
	// ReceiptEncodeError makes the codec fail while Gent verifies the batch digest.
	ReceiptEncodeError ReplayFault = "receipt_encode_error"
	// CodecLimit sets the reader's byte limit below the size of the first row.
	CodecLimit ReplayFault = "codec_limit"
	// Duplicate redelivers the latest accepted row unchanged.
	Duplicate ReplayFault = "duplicate"
	// OlderDuplicate redelivers a receipt that only the complete archive still remembers.
	OlderDuplicate ReplayFault = "older_duplicate"
)

// ReplayExpectation describes the typed result or wrapped cause for one target.
// Use errors.Is for Err; the real decoder supplies the field and run details.
type ReplayExpectation struct {
	Status gent.ApplyStateStatus
	Reason gent.ApplyFailureReason
	Err    error
}

// StoredCase contains everything the application needs to seed a DB and read the candidate.
// Use Reader to replay the stored prefix and candidate through the application.
// OriginalReceipt identifies the candidate before the fault. AcceptedCursor is the run's
// accepted head before the fault. Redelivering an older batch does not move that head back.
type StoredCase struct {
	RunId           string
	Prefix          RunPrefix
	Row             gent.StoredBatch
	OriginalReceipt gent.BatchReceipt
	AcceptedCursor  int
	Reader          *gent.CodecRegistry
	WantView        ReplayExpectation
	WantState       ReplayExpectation
}

func storedCase(prefix RunPrefix, row gent.StoredBatch) StoredCase {
	return StoredCase{
		RunId: prefix.a.id, Prefix: prefix, Row: row, Reader: prefix.a.codecs,
		OriginalReceipt: row.Receipt,
		AcceptedCursor:  max(prefix.Cursor(), row.Receipt.LastEventSequenceNumber),
	}
}

// ReplayCase builds an independent case with real accepted rows. Only the selected boundary
// differs: the document, its indexed receipt, the prior cursor, or the reader configuration.
func ReplayCase(t testing.TB, fault ReplayFault) StoredCase {
	t.Helper()
	switch fault {
	case UnknownCodec, DecodeError, ReceiptEncodeError:
		return codecCase(t, fault)
	}
	run := Record(t, Scenario{})
	check(t, run.Err)
	rows := run.Rows()
	c := storedCase(run.Prefix(1), rows[1])
	want := ReplayExpectation{Status: gent.ApplyInvalid, Reason: gent.ApplyReasonInvalidData}
	mismatch := ReplayExpectation{Status: gent.ApplyInvalid, Reason: gent.ApplyReasonReceiptMismatch}
	switch fault {
	case ReceiptIDMismatch:
		c.Row.Receipt.BatchId = "different-receipt"
		want = mismatch
	case ReceiptStartMismatch, ReceiptEndMismatch:
		// Shorten a multi-event row so the indexed range stays inside the accepted run
		// and its start stays distinct from every earlier row's start.
		last := len(rows) - 1
		c = storedCase(run.Prefix(last), rows[last])
		if c.Row.Receipt.FirstEventSequenceNumber >= c.Row.Receipt.LastEventSequenceNumber {
			t.Fatal("genttest: a receipt range mismatch needs a multi-event final batch")
		}
		if fault == ReceiptStartMismatch {
			c.Row.Receipt.FirstEventSequenceNumber++
		} else {
			c.Row.Receipt.LastEventSequenceNumber--
		}
		want = mismatch
	case WrongRun:
		other := Record(t, Scenario{})
		check(t, other.Err)
		c = storedCase(run.Prefix(1), other.Rows()[1])
	case Gap:
		c = storedCase(run.Prefix(1), rows[2])
		want = ReplayExpectation{Status: gent.ApplyCursorConflict}
	case Duplicate:
		c = storedCase(run.Prefix(1), rows[0])
		want = ReplayExpectation{Status: gent.ApplyDuplicate}
	case OlderDuplicate:
		c = storedCase(run.Prefix(2), rows[0])
		c.WantView = ReplayExpectation{Status: gent.ApplyDuplicate}
		c.WantState = ReplayExpectation{Status: gent.ApplyReceiptRequired}
		return c
	case DamagedJSON:
		c.Row.Document = c.Row.Document[:len(c.Row.Document)/2]
	case CodecLimit:
		c = storedCase(run.Prefix(0), rows[0])
		c.Reader = gent.NewCodecRegistry(gent.WithCodecLimits(
			gent.CodecLimits{MaxEncodedBytes: len(c.Row.Document) - 1}))
	case UnsupportedFormat:
		var header map[string]json.RawMessage
		check(t, json.Unmarshal(c.Row.Document, &header))
		var version int
		check(t, json.Unmarshal(header["formatVersion"], &version))
		next, err := json.Marshal(version + 1)
		check(t, err)
		header["formatVersion"] = next
		c.Row.Document, err = json.Marshal(header)
		check(t, err)
		want = ReplayExpectation{Status: gent.ApplyIncompatible,
			Reason: gent.ApplyReasonUnsupportedFormat}
	case DamagedDigest, NewerRunSchema, UnsupportedCheckpoint, Overlap:
		b := c.Row.Batch(t, c.Reader)
		switch fault {
		case DamagedDigest:
			b.BatchId = "damaged"
		case NewerRunSchema:
			b.SchemaVersion++
			want = ReplayExpectation{Status: gent.ApplyIncompatible,
				Reason: gent.ApplyReasonUnsupportedRunSchema}
		case UnsupportedCheckpoint:
			b.Checkpoint.SchemaVersion++
			want = ReplayExpectation{Status: gent.ApplyIncompatible,
				Reason: gent.ApplyReasonUnsupportedCheckpoint}
		case Overlap:
			first := rows[0].Batch(t, c.Reader)
			b.PreviousEventSequenceNumber = first.PreviousEventSequenceNumber
			b.Events = append(first.Events, b.Events...)
			want = ReplayExpectation{Status: gent.ApplyCursorConflict}
		}
		var err error
		if fault != DamagedDigest {
			b.BatchId, err = gent.BatchDigest(b, c.Reader)
			check(t, err)
		}
		c.Row.Document, err = c.Reader.Marshal(b)
		check(t, err)
		c.Row.Receipt = b.Receipt()
	default:
		t.Fatalf("genttest: unknown replay fault %q", fault)
	}
	c.WantView, c.WantState = want, want
	return c
}

type caseValue string

type caseCodec struct{ decodeErr, encodeErr error }

func (caseCodec) Type() string { return "genttest/replay-case" }
func (caseCodec) Version() int { return 1 }

func (c caseCodec) Encode(value any) (json.RawMessage, error) {
	if c.encodeErr != nil {
		return nil, c.encodeErr
	}
	return json.Marshal(value.(caseValue))
}

func (c caseCodec) Decode(data json.RawMessage) (any, error) {
	if c.decodeErr != nil {
		return nil, c.decodeErr
	}
	var v caseValue
	err := json.Unmarshal(data, &v)
	return v, err
}

func codecCase(t testing.TB, fault ReplayFault) StoredCase {
	t.Helper()
	writer := gent.NewCodecRegistry()
	check(t, writer.Register(caseValue(""), caseCodec{}))
	run := Record(t, Scenario{Codecs: writer, Steps: Script{
		CommonEvent{Name: "genttest:binding", Data: caseValue("saved")}, Answer{Text: "Done"},
	}})
	check(t, run.Err)
	var cursor int
	for _, event := range run.RunView(t).Activity {
		if event.EventName == "genttest:binding" {
			cursor = event.EventSequenceNumber
			break
		}
	}
	index := -1
	for i, row := range run.a.rows {
		receipt := row.Receipt
		if cursor >= receipt.FirstEventSequenceNumber && cursor <= receipt.LastEventSequenceNumber {
			index = i
			break
		}
	}
	if index < 0 {
		t.Fatal("genttest: the registered application value did not reach a stored batch")
	}
	c := storedCase(run.Prefix(index), run.Rows()[index])
	c.Reader = gent.NewCodecRegistry()
	want := ReplayExpectation{Status: gent.ApplyIncompatible, Reason: gent.ApplyReasonCodecUnavailable}
	if fault != UnknownCodec {
		err := errors.New("genttest: scripted application codec failure")
		codec := caseCodec{}
		if fault == DecodeError {
			codec.decodeErr = err
		} else {
			codec.encodeErr = err
		}
		check(t, c.Reader.Register(caseValue(""), codec))
		want = ReplayExpectation{Err: err}
	}
	c.WantView, c.WantState = want, want
	return c
}
