package gent

import (
	"context"
	"fmt"
)

// StoredSnapshot holds one RunStateSnapshot and its independently stored event number.
type StoredSnapshot struct {
	Document    []byte
	EventNumber int
}

// LoadRunOptions selects a run, its accepted head and an optional starting snapshot.
type LoadRunOptions struct {
	RunId           string
	LastEventNumber int
	Snapshot        *StoredSnapshot
	PageSize        int
}

// LoadRunState verifies the supplied RunStateSnapshot before reading any tail rows.
// Silently falling back to full replay could hide storage corruption or a wrong run ID.
func LoadRunState(
	ctx context.Context, codecs *CodecRegistry, read BatchReader, options LoadRunOptions,
) (*RunState, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	state := NewRunState(options.RunId)
	if snapshot := options.Snapshot; snapshot != nil {
		loaded, err := snapshot.load(codecs, options.RunId)
		if err != nil {
			return nil, fmt.Errorf("gent: load run %q snapshot at event %d: %w",
				options.RunId, snapshot.EventNumber, err)
		}
		state = loaded
	}
	err := state.Replay(ctx, codecs, read, ReplayOptions{
		LastEventNumber: options.LastEventNumber, PageSize: options.PageSize,
	})
	if err != nil {
		return nil, err
	}
	return state, nil
}

func (snapshot *StoredSnapshot) load(codecs *CodecRegistry, runId string) (*RunState, error) {
	if codecs == nil {
		return nil, fmt.Errorf("%w: snapshot needs a codec registry", ErrIncompatibleCodec)
	}
	loaded, err := codecs.UnmarshalRunState(snapshot.Document)
	if err != nil {
		return nil, err
	}
	switch loaded.Status {
	case RunStateIncompatible:
		return nil, fmt.Errorf("%w: %s", ErrIncompatibleCodec, loaded.Detail)
	case RunStateInvalid:
		return nil, fmt.Errorf("%w: %s", ErrInvalidArchive, loaded.Detail)
	}
	state := loaded.State
	if state.RunId() != runId {
		return nil, fmt.Errorf("%w: snapshot belongs to %q", ErrWrongRun, state.RunId())
	}
	if cursor := state.LastAppliedEventSequenceNumber(); cursor != snapshot.EventNumber {
		return nil, fmt.Errorf("%w: snapshot contains event %d", ErrReceiptMismatch, cursor)
	}
	return state, nil
}
