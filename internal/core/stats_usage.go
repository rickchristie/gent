package gent

// ModelUsage reports tokens for one provider and model. Cached input is part of input.
type ModelUsage struct {
	Provider          string
	Model             string
	InputTokens       int
	CachedInputTokens int
	OutputTokens      int
}

// ModelUsages reads all run totals from the same counters that enforce model limits.
func ModelUsages(stats StatsReader) []ModelUsage {
	return readUsage(stats, func(s StatsReader) []ModelUsage {
		return modelUsages(s.Models(), s.GetCounter)
	})
}

// TurnModelUsages uses the saved turn baseline for each pair, including after recovery.
func TurnModelUsages(stats StatsReader) []ModelUsage {
	return readUsage(stats, func(s StatsReader) []ModelUsage {
		return modelUsages(s.Models(), s.GetTurnCounter)
	})
}

// UsageFor reads one pair without scanning unrelated counters.
func UsageFor(stats StatsReader, provider, model string) ModelUsage {
	return readUsage(stats, func(s StatsReader) ModelUsage {
		return modelUsage(s.GetCounter, provider, model)
	})
}

// A completion updates all token counters together. Hold one read lock for the entire
// measurement so a concurrent response or turn reset cannot split a row across updates.
// Use the underlying values while locked. The public getters would take the lock again.
func readUsage[T any](stats StatsReader, read func(StatsReader) T) T {
	if live, ok := stats.(*ExecutionStats); ok {
		live.mu.RLock()
		defer live.mu.RUnlock()
		return read(live.statValues)
	}
	return read(stats)
}

func modelUsages(models []StatModel, get func(StatKey) int) []ModelUsage {
	if len(models) == 0 {
		return nil
	}
	rows := make([]ModelUsage, len(models))
	for i, model := range models {
		rows[i] = modelUsage(get, model.Provider, model.Name)
	}
	return rows
}

func modelUsage(get func(StatKey) int, provider, model string) ModelUsage {
	suffix := modelSuffix(provider, model)
	return ModelUsage{
		Provider:          provider,
		Model:             model,
		InputTokens:       get(modelInput + suffix),
		CachedInputTokens: get(modelCachedInput + suffix),
		OutputTokens:      get(modelOutput + suffix),
	}
}
