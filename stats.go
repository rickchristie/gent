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
