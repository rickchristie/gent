package gent

// ModelUsage reports tokens for one provider and model. Cached input is part of input.
type ModelUsage struct {
	Provider          string
	Model             string
	InputTokens       int
	CachedInputTokens int
	OutputTokens      int
}

// TokenUsage holds the counts for one pair. InputTokens includes CachedInputTokens.
type TokenUsage struct {
	InputTokens       int `json:"inputTokens"`
	CachedInputTokens int `json:"cachedInputTokens"`
	OutputTokens      int `json:"outputTokens"`
}

// ModelUsagesByProvider uses the provider and model names as JSON object keys.
type ModelUsagesByProvider map[string]map[string]TokenUsage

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

// UsageByProvider groups the cumulative counters for independent storage.
func UsageByProvider(stats StatsReader) ModelUsagesByProvider {
	return readUsage(stats, func(s StatsReader) ModelUsagesByProvider {
		return usageByProvider(s.Models(), s.GetCounter)
	})
}

// TurnUsageByProvider reads the same pairs against the current turn's saved baseline.
func TurnUsageByProvider(stats StatsReader) ModelUsagesByProvider {
	return readUsage(stats, func(s StatsReader) ModelUsagesByProvider {
		return usageByProvider(s.Models(), s.GetTurnCounter)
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
	tokens := tokenUsage(get, provider, model)
	return ModelUsage{
		Provider:          provider,
		Model:             model,
		InputTokens:       tokens.InputTokens,
		CachedInputTokens: tokens.CachedInputTokens,
		OutputTokens:      tokens.OutputTokens,
	}
}

// Build the caller's maps directly. A recorder can request this on every batch, including
// the first one before any calls, when the JSON document must be {}.
func usageByProvider(models []StatModel, get func(StatKey) int) ModelUsagesByProvider {
	usage := make(ModelUsagesByProvider)
	for _, model := range models {
		byModel := usage[model.Provider]
		if byModel == nil {
			byModel = make(map[string]TokenUsage)
			usage[model.Provider] = byModel
		}
		byModel[model.Name] = tokenUsage(get, model.Provider, model.Name)
	}
	return usage
}

func tokenUsage(get func(StatKey) int, provider, model string) TokenUsage {
	suffix := modelSuffix(provider, model)
	return TokenUsage{
		InputTokens:       get(modelInput + suffix),
		CachedInputTokens: get(modelCachedInput + suffix),
		OutputTokens:      get(modelOutput + suffix),
	}
}
