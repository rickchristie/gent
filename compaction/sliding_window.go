package compaction

import (
	"context"

	"github.com/rickchristie/gent"
)

// SlidingWindowStrategy keeps the last N entries in the
// scratchpad, discarding older ones. Pinned entries
// (those with importance score >= ImportanceScorePinned) are
// always preserved regardless of the window size — they are
// "bonus slots" that do not count toward the window.
//
// Example:
//
//	// Keep last 10 entries (plus any pinned)
//	strategy := compaction.NewSlidingWindow(10)
type SlidingWindowStrategy struct {
	windowSize int
}

// NewSlidingWindow creates a SlidingWindowStrategy that
// keeps the last windowSize entries.
// Panics if windowSize < 1.
func NewSlidingWindow(
	windowSize int,
) *SlidingWindowStrategy {
	if windowSize < 1 {
		panic(
			"gent: SlidingWindow windowSize must be >= 1",
		)
	}
	return &SlidingWindowStrategy{windowSize: windowSize}
}

// Compact counts only optional groups. Protected groups keep their original positions.
func (s *SlidingWindowStrategy) Compact(
	_ context.Context, session *gent.CompactionSession,
) (*gent.CompactionPlan, error) {
	protected := make(map[*gent.CompactionMessage]bool, len(session.Protected))
	for _, m := range session.Protected {
		protected[m] = true
	}
	var optional gent.Messages
	for _, m := range session.Active {
		if !protected[m] {
			optional = append(optional, m)
		}
	}
	_, recent := session.Split(optional, s.windowSize)
	return session.Compose(session.InOrder(recent, session.Protected))
}
