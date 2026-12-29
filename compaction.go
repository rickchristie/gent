package gent

import (
	core "github.com/rickchristie/gent/internal/core"
)

// CompactionTrigger decides WHEN scratchpad compaction should
// run.
//
// The executor checks the trigger at the start of each loop
// iteration (including the first turn iteration), before BeforeIterationEvent is
// published. If ShouldCompact returns true, the configured
// CompactionStrategy.Compact is called.
//
// # Available Implementations
//
//   - compaction.NewStatThresholdTrigger: fires when stat
//     thresholds are exceeded (counter deltas or gauge
//     absolutes)
//
// # Implementing Custom Triggers
//
//	type TokenBudgetTrigger struct {
//	    maxTokens int
//	}
//
//	func (t *TokenBudgetTrigger) ShouldCompact(
//	    execCtx *ExecutionContext,
//	) (bool, error) {
//	    return execCtx.Stats().GetTotalTokens() > t.maxTokens, nil
//	}
type CompactionTrigger = core.CompactionTrigger

// CompactionStrategy prepares the next conversation with public message operations.
// The Runner accepts its plan, source links and statistics together at a savepoint.
type CompactionStrategy = core.CompactionStrategy

// CompactionSession belongs to one Compact call. Its selections have independent slice slots.
// Use earlier, err := session.Remove(session.Users, session.Task...) to select earlier prompts.
// Get returns all selected versions of a key. GetLatest uses acceptance order.
// Standard summarization keeps the complete current task. A custom strategy controls its selection.
type CompactionSession = core.CompactionSession

// CompactionPlan is the validated result of CompactionSession.Compose.
type CompactionPlan = core.CompactionPlan

// CompactionInfo describes the attempt before any summary calls.
type CompactionInfo = core.CompactionInfo

// CompactionMessage is a read-only message handle valid in one session.
type CompactionMessage = core.CompactionMessage

// Messages is an ordered selection of complete message groups.
type Messages = core.Messages

// ContextRefresh renders a named application message from current LoopData.
type ContextRefresh = core.ContextRefresh

// ContextRefreshInput borrows the current text, data and frozen attempt statistics.
type ContextRefreshInput = core.ContextRefreshInput

// ContextRefreshResult supplies the complete new text parts.
type ContextRefreshResult = core.ContextRefreshResult

// SummaryOptions selects the model and optional prompts for Summarize.
// SummaryWrapper changes the default <prior_work_summary> section for the next agent.
// Return the answer unchanged to omit the tags. Gent still adds its introduction.
// Set Retained to the messages that will accompany the summary when that choice is known.
type SummaryOptions = core.SummaryOptions
