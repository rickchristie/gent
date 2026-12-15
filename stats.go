package gent

import (
	core "github.com/rickchristie/gent/internal/core"
)

// StatsReader reads cumulative counters, turn usage and current gauges. ExecutionContext.Stats
// includes provisional updates. Use batch.Runtime.Stats(), view.Runtime.Stats() or state.Stats()
// for a saved position. Counters, Gauges and Models return independent values.
type StatsReader = core.StatsReader

// StatModel identifies the provider and model recorded on a completed model call.
// An empty field means the caller did not supply that part of the identity.
type StatModel = core.StatModel

// ModelUsage reports tokens for one provider and model. InputTokens includes CachedInputTokens.
// A zero count can mean the provider did not report usage. Applications supply prices and rates.
type ModelUsage = core.ModelUsage

// ModelUsages returns run totals in stats.Models order, or nil before the first recorded model.
// The rows are independent of later updates. Live readings can include work not yet saved.
func ModelUsages(stats StatsReader) []ModelUsage {
	return core.ModelUsages(stats)
}

// TurnModelUsages returns usage since the current turn began, in the same order as ModelUsages.
// A model used only on earlier turns has zero counts. Continue preserves the turn baseline.
func TurnModelUsages(stats StatsReader) []ModelUsage {
	return core.TurnModelUsages(stats)
}

// UsageFor reads run totals for one provider and model without listing the other pairs.
// A missing pair returns the requested names and zero counts.
func UsageFor(stats StatsReader, provider, model string) ModelUsage {
	return core.UsageFor(stats, provider, model)
}

// ExecutionStats stores cumulative counters, accepted turn baselines, and current-turn gauges.
// Counter changes are monotonic. NewTurn resets gauges and records new baselines; Continue and
// Restore preserve them. Updates check configured limits. Methods are safe for concurrent use.
type ExecutionStats = core.ExecutionStats

// NewExecutionStats creates a new ExecutionStats instance without
// context association. Use this for standalone stats that don't need
// limit checking.
func NewExecutionStats() *ExecutionStats {
	return core.NewExecutionStats()
}
