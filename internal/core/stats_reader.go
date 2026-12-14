package gent

import "maps"

// StatsReader reads cumulative counters, turn usage and current gauges. A live reader includes
// provisional work. A saved reader describes one accepted position. Counters, Gauges and Models
// return independent values that the caller can change.
type StatsReader interface {
	// GetCounter returns the run total, or zero for a missing key.
	GetCounter(key StatKey) int
	// GetTurnCounter subtracts the baseline accepted at the start of this turn.
	GetTurnCounter(key StatKey) int
	// GetGauge returns the current turn reading, or zero for a missing key.
	GetGauge(key StatKey) float64
	// Counters returns the cumulative counters without the turn baselines.
	Counters() map[string]int
	// Gauges returns the current turn readings.
	Gauges() map[string]float64
	// Models lists recorded provider and model pairs in provider and name order.
	Models() []StatModel
}

// Both readers use the same counter arithmetic. ExecutionStats locks the live maps. A saved
// runtime already owns stable maps, so individual reads do not copy them.
type statValues struct {
	counters      map[string]int
	turnBaselines map[string]int
	gauges        map[string]float64
}

// Stats reads the root context at this savepoint. It also works before the first batch, when
// all readings are zero. A later Apply replaces the runtime and leaves this reader unchanged.
func (r *RuntimeState) Stats() StatsReader {
	if len(r.Contexts) == 0 {
		return statValues{}
	}
	root := &r.Contexts[0]
	return statValues{root.Counters, root.TurnCounterBaselines, root.Gauges}
}

// Stats reads accepted usage after full replay or loading a RunStateSnapshot and its tail.
// Call it before transferring the state to Runner.Restore.
func (state *RunState) Stats() StatsReader {
	return state.data.Runtime.Stats()
}

func (v statValues) GetCounter(key StatKey) int {
	return v.counters[string(key)]
}

func (v statValues) GetTurnCounter(key StatKey) int {
	return v.GetCounter(key) - v.turnBaselines[string(key)]
}

func (v statValues) GetGauge(key StatKey) float64 {
	return v.gauges[string(key)]
}

func (v statValues) Counters() map[string]int {
	result := make(map[string]int, len(v.counters))
	maps.Copy(result, v.counters)
	return result
}

func (v statValues) Gauges() map[string]float64 {
	result := make(map[string]float64, len(v.gauges))
	maps.Copy(result, v.gauges)
	return result
}
