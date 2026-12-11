package trace

import "github.com/rickchristie/gent"

// ErrReplayUnavailable means the requested event range is no longer in memory.
var ErrReplayUnavailable = gent.ErrReplayUnavailable

// CanStitch reports whether the first buffered event could stitch to a snapshot.
func CanStitch(
	snapshotLastEventSequenceNumber int,
	firstBufferedEventSequenceNumber int,
) bool {
	return snapshotLastEventSequenceNumber >= 0 && firstBufferedEventSequenceNumber > 0 &&
		firstBufferedEventSequenceNumber-1 <= snapshotLastEventSequenceNumber
}

// StitchStatus describes whether buffered events can be applied to a snapshot.
type StitchStatus string

const (
	// StitchStatusInvalid means the saved cursor is negative or an event position is nonpositive.
	StitchStatusInvalid StitchStatus = "invalid"
	// StitchStatusOK means buffered events can follow the saved cursor without a gap.
	StitchStatusOK StitchStatus = "ok"
	// StitchStatusGap means an event is missing between the saved cursor and buffered events.
	StitchStatusGap StitchStatus = "gap"
	// StitchStatusUnsorted means buffered event sequence numbers are not strictly increasing.
	StitchStatusUnsorted StitchStatus = "unsorted"
)

// StitchResult describes the result of validating buffered trace events.
// EventSequenceNumber fields refer to the same ordered positions as Event.EventSequenceNumber.
// Missing positions are greater than MissingAfterEventSequenceNumber and less than
// MissingBeforeEventSequenceNumber.
type StitchResult struct {
	Status                           StitchStatus `json:"status"`
	SnapshotLastEventSequenceNumber  int          `json:"snapshotLastEventSequenceNumber"`
	FirstBufferedEventSequenceNumber int          `json:"firstBufferedEventSequenceNumber,omitempty"`
	MissingAfterEventSequenceNumber  int          `json:"missingAfterEventSequenceNumber,omitempty"`
	MissingBeforeEventSequenceNumber int          `json:"missingBeforeEventSequenceNumber,omitempty"`
}

// ValidateStitch validates that events are sorted, contiguous, and can apply to a snapshot.
func ValidateStitch(snapshotLastEventSequenceNumber int, events []*Event) StitchResult {
	result := StitchResult{
		Status:                          StitchStatusOK,
		SnapshotLastEventSequenceNumber: snapshotLastEventSequenceNumber,
	}
	if snapshotLastEventSequenceNumber < 0 {
		result.Status = StitchStatusInvalid
		return result
	}

	var previous int
	for _, event := range events {
		if event == nil {
			continue
		}
		if previous == 0 {
			result.FirstBufferedEventSequenceNumber = event.EventSequenceNumber
		}
		if event.EventSequenceNumber <= 0 {
			result.Status = StitchStatusInvalid
			return result
		}
		if event.EventSequenceNumber <= previous {
			result.Status = StitchStatusUnsorted
			return result
		}
		if previous > 0 && event.EventSequenceNumber-1 != previous {
			result.Status = StitchStatusGap
			result.MissingAfterEventSequenceNumber = previous
			result.MissingBeforeEventSequenceNumber = event.EventSequenceNumber
			return result
		}
		previous = event.EventSequenceNumber
	}

	for _, event := range events {
		if event == nil || event.EventSequenceNumber <= snapshotLastEventSequenceNumber {
			continue
		}
		if event.EventSequenceNumber-1 != snapshotLastEventSequenceNumber {
			result.Status = StitchStatusGap
			result.MissingAfterEventSequenceNumber = snapshotLastEventSequenceNumber
			result.MissingBeforeEventSequenceNumber = event.EventSequenceNumber
		}
		return result
	}
	return result
}
