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
// Standard summarization uses only these public operations so applications can adapt its policy.
// Compose selects the conversation only. The saved system prefix stays separate. A custom
// loop or BeforeModelCall Hook can still change the effective request recorded in RunView.
type CompactionStrategy = core.CompactionStrategy

// CompactionSession belongs to one Compact call. Its selections have independent slice slots.
// Use earlier, err := session.Remove(session.Users, session.Task...) to select earlier prompts.
// Get returns all selected versions of a key. GetLatest uses acceptance order.
// Standard summarization keeps the complete current task. A custom strategy controls its selection.
// Task includes the latest active application values, even for keys omitted on this turn.
// It can overlap Users, Work and Protected. Remove overlaps by identity before composing.
// Use SummaryMessages to prepare selected history and Message to add request instructions.
// The standard strategy includes protected groups and excludes only recent work.
// Handles and their contents are read-only. Only the order and slots of a selection are yours.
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
// A refresh changes the next main request. A later summary can include that context
// block, so use keys and values that both providers may receive. An interrupted attempt
// can repeat this callback. Do not modify borrowed data or perform external writes.
type ContextRefresh = core.ContextRefresh

// ContextRefreshInput borrows the current text, data and frozen attempt statistics.
type ContextRefreshInput = core.ContextRefreshInput

// ContextRefreshResult supplies the complete new text parts.
type ContextRefreshResult = core.ContextRefreshResult

// SummaryOptions selects the model role and the rendering of its answer.
// Use CompactionSession.SummaryMessages to prepare history and Message for instructions.
// Summarize sends the resulting list in order. It adds no system messages or final prompt.
// SummaryWrapper changes the default <prior_work_summary> section for the next agent.
// Return the answer unchanged to omit the tags. Gent still adds its introduction.
type SummaryOptions = core.SummaryOptions
