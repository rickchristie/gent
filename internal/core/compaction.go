package gent

import "context"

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
type CompactionTrigger interface {
	// ShouldCompact returns true if compaction should run now.
	// Called by the executor at the start of each loop
	// iteration, including the first iteration of a turn.
	//
	// The ExecutionContext provides access to stats, loop
	// data, and iteration count for making the decision.
	ShouldCompact(execCtx *ExecutionContext) (bool, error)

	// NotifyCompacted is called after a successful
	// compaction. Implementations use this to update
	// internal state (e.g., snapshot counter values for
	// delta-based triggers).
	NotifyCompacted(execCtx *ExecutionContext) error
}

// CompactionStrategy prepares the next conversation without writing history. A failed
// attempt leaves the last accepted turn available for Restore and Continue. The Runner
// commits the plan, trigger baseline, counters and checkpoint together.
type CompactionStrategy interface {
	Compact(ctx context.Context, session *CompactionSession) (*CompactionPlan, error)
}

// ContextRefresh renders one active application message. It may run again after interruption.
// Do not modify or retain borrowed data or perform external writes.
type ContextRefresh func(context.Context, *ContextRefreshInput) (*ContextRefreshResult, error)

type ContextRefreshInput struct {
	Key         string
	CurrentText string
	Data        LoopData
	Info        *CompactionInfo
	MaxBytes    int
}

type ContextRefreshResult struct{ Parts []ContentPart }

type CompactionInfo struct {
	RunId     string
	TurnId    string
	Iteration int
	Stats     StatsReader
}

type SummaryOptions struct {
	ModelId      string
	SystemPrompt string
	UserPrompt   string
	// SummaryWrapper receives the complete answer before Gent adds its introduction.
	// Nil uses the default tags. A blank result stops compaction. Preserve the information
	// and use a deterministic function safe for concurrent calls.
	SummaryWrapper func(summary string) string
	// SingleMessage omits the system prompt for a combined template.
	SingleMessage bool
	// Retained lists the complete message groups the strategy plans to keep beside the
	// summary. Nil leaves retention unspecified. An empty selection means none. Gent
	// labels the selected versions without copying other retained content into the prompt.
	// Compose still determines the actual conversation.
	Retained Messages
}
