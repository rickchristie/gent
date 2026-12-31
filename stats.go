package gent

import (
	core "github.com/rickchristie/gent/internal/core"
)

// StatsReader reads cumulative counters, turn usage and current gauges. ExecutionContext.Stats
// includes provisional updates. Use batch.Runtime.Stats(), view.Runtime.Stats() or state.Stats()
// for a saved position. Counters, Gauges and Models return independent values.
// NewTurn records the baseline for each cumulative counter and resets turn gauges. For a
// baseline of 120 and a total of 127, GetTurnCounter returns 7. Restore and Continue keep
// that usage even when the new worker supplies a different context deadline or limit.
type StatsReader = core.StatsReader

// StatModel identifies the provider and model recorded on a completed model call.
// An empty field means the caller did not supply that part of the identity.
type StatModel = core.StatModel

// ModelUsage reports tokens for one provider and model. InputTokens includes CachedInputTokens.
// A zero count can mean the provider did not report usage. Applications supply prices and rates.
type ModelUsage = core.ModelUsage

// TokenUsage holds one model's token counts. InputTokens includes CachedInputTokens.
// A zero count can mean the provider did not report usage.
type TokenUsage = core.TokenUsage

// ModelUsagesByProvider indexes counts by provider and then model, including empty names.
// A missing pair returns a zero TokenUsage. Use encoding/json to store and read the map
// without a CodecRegistry.
type ModelUsagesByProvider = core.ModelUsagesByProvider

// UsageByProvider returns independent run totals for each recorded provider and model.
// Before the first model call it returns an empty map that marshals to {}. Use
// batch.Runtime.Stats() in Recorder.Save to store the totals at the batch's position.
func UsageByProvider(stats StatsReader) ModelUsagesByProvider {
	return core.UsageByProvider(stats)
}

// TurnUsageByProvider returns independent counts since the current turn began.
// It includes the same pairs as UsageByProvider, with zero counts for models used only
// in earlier turns. Continue and Restore preserve the baseline.
func TurnUsageByProvider(stats StatsReader) ModelUsagesByProvider {
	return core.TurnUsageByProvider(stats)
}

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
