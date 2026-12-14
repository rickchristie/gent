package gent

import (
	"net/url"
	"slices"
	"strings"
)

// StatModel uses the identity of AfterModelCallEvent. A returned model version or a routing
// alias in the provider response must not change which configured limit applies.
type StatModel struct {
	Provider string
	Name     string
}

// Keep these keys outside the original model-name prefixes. An existing prefix limit must
// continue to see exactly one counter per name even when several providers share that name.
const (
	modelInput       StatKey = "gent:model_input_tokens:"
	modelCachedInput StatKey = "gent:model_cached_input_tokens:"
	modelOutput      StatKey = "gent:model_output_tokens:"
	modelTotal       StatKey = "gent:model_total_tokens:"
)

// Only the provider needs escaping. Everything after the first slash belongs to the model,
// including any slashes in a routed model name.
func modelSuffix(provider, model string) StatKey {
	return StatKey(url.PathEscape(provider) + "/" + model)
}

// InputTokensFor counts input including cache reads for one provider and model.
func InputTokensFor(provider, model string) StatKey {
	return modelInput + modelSuffix(provider, model)
}

// CachedInputTokensFor counts reported cache reads for one provider and model.
func CachedInputTokensFor(provider, model string) StatKey {
	return modelCachedInput + modelSuffix(provider, model)
}

// OutputTokensFor counts reported output for one provider and model.
func OutputTokensFor(provider, model string) StatKey {
	return modelOutput + modelSuffix(provider, model)
}

// TotalTokensFor counts input plus output for one provider and model.
func TotalTokensFor(provider, model string) StatKey {
	return modelTotal + modelSuffix(provider, model)
}

func (v statValues) Models() []StatModel {
	// Each completed call records an input key even if the provider reported no usage.
	// Enumerating these keys avoids a separate, independently persisted model index.
	var models []StatModel
	for key := range v.counters {
		suffix, ok := strings.CutPrefix(key, string(modelInput))
		if !ok {
			continue
		}
		encoded, name, ok := strings.Cut(suffix, "/")
		if !ok {
			continue
		}
		provider, err := url.PathUnescape(encoded)
		if err != nil {
			continue
		}
		models = append(models, StatModel{Provider: provider, Name: name})
	}
	slices.SortFunc(models, func(a, b StatModel) int {
		if a.Provider != b.Provider {
			return strings.Compare(a.Provider, b.Provider)
		}
		return strings.Compare(a.Name, b.Name)
	})
	return models
}

// A completion is one measurement. Update every breakdown together so a reader cannot see
// input from one response and a total from the previous response. Check limits after unlocking.
func (s *ExecutionStats) recordModelUsage(e *AfterModelCallEvent, currentIteration bool) {
	cached := 0
	if e.Response != nil && e.Response.Info != nil {
		cached = e.Response.Info.CachedInputTokens
	}
	total := e.InputTokens + e.OutputTokens
	suffix := modelSuffix(e.Provider, e.Model)
	name := StatKey(e.Model)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.counters[string(SCInputTokens)] += e.InputTokens
	s.counters[string(SCCachedInputTokens)] += cached
	s.counters[string(SCOutputTokens)] += e.OutputTokens
	s.counters[string(SCTotalTokens)] += total
	s.counters[string(modelInput+suffix)] += e.InputTokens
	s.counters[string(modelCachedInput+suffix)] += cached
	s.counters[string(modelOutput+suffix)] += e.OutputTokens
	s.counters[string(modelTotal+suffix)] += total
	if name != "" {
		s.counters[string(SCInputTokensFor+name)] += e.InputTokens
		s.counters[string(SCCachedInputTokensFor+name)] += cached
		s.counters[string(SCOutputTokensFor+name)] += e.OutputTokens
		s.counters[string(SCTotalTokensFor+name)] += total
	}

	// Late completions retain the iteration in which the stream started. They contribute to
	// the run counters but must not change gauges already reset for a newer iteration.
	if !currentIteration {
		return
	}
	s.gauges[string(SGInputTokensLastIteration)] += float64(e.InputTokens)
	s.gauges[string(SGOutputTokensLastIteration)] += float64(e.OutputTokens)
	s.gauges[string(SGTotalTokensLastIteration)] += float64(total)
	if name != "" {
		s.gauges[string(SGInputTokensLastIterationFor+name)] += float64(e.InputTokens)
		s.gauges[string(SGOutputTokensLastIterationFor+name)] += float64(e.OutputTokens)
		s.gauges[string(SGTotalTokensLastIterationFor+name)] += float64(total)
	}
}
