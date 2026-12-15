package gent_test

import (
	"context"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/genttest"
	"github.com/stretchr/testify/assert"
)

// Save the same projection a dashboard can store in its transaction, before Gent advances.
type statsRecorder struct {
	*recoveryStore
	counters []map[string]int
	gauges   []map[string]float64
	usage    []modelTotals
}

func (s *statsRecorder) Save(ctx context.Context, batch *gent.SaveBatch,
	capture func() (*gent.RunState, error),
) error {
	stats := batch.Runtime.Stats()
	if err := s.recoveryStore.Save(ctx, batch, capture); err != nil {
		return err
	}
	s.counters = append(s.counters, stats.Counters())
	s.gauges = append(s.gauges, stats.Gauges())
	s.usage = append(s.usage, readModelTotals(stats))
	return nil
}

type modelTotals struct {
	run, turn                  []gent.ModelUsage
	byProvider, turnByProvider gent.ModelUsagesByProvider
}

func readModelTotals(stats gent.StatsReader) modelTotals {
	return modelTotals{gent.ModelUsages(stats), gent.TurnModelUsages(stats),
		gent.UsageByProvider(stats), gent.TurnUsageByProvider(stats)}
}

type tokenCounts struct{ input, cached, output, total int }

func (counts tokenCounts) usage(id gent.StatModel) gent.ModelUsage {
	return gent.ModelUsage{Provider: id.Provider, Model: id.Name, InputTokens: counts.input,
		CachedInputTokens: counts.cached, OutputTokens: counts.output}
}

func (counts tokenCounts) tokens() gent.TokenUsage {
	return gent.TokenUsage{InputTokens: counts.input, CachedInputTokens: counts.cached,
		OutputTokens: counts.output}
}

type usageReading struct {
	all, byName, first, second tokenCounts
	custom                     int
}

func readUsage(get func(gent.StatKey) int) usageReading {
	pair := func(provider string) tokenCounts {
		return tokenCounts{
			get(gent.InputTokensFor(provider, "shared")),
			get(gent.CachedInputTokensFor(provider, "shared")),
			get(gent.OutputTokensFor(provider, "shared")),
			get(gent.TotalTokensFor(provider, "shared")),
		}
	}
	return usageReading{
		all: tokenCounts{get(gent.SCInputTokens), get(gent.SCCachedInputTokens),
			get(gent.SCOutputTokens), get(gent.SCTotalTokens)},
		byName: tokenCounts{get(gent.SCInputTokensFor + "shared"),
			get(gent.SCCachedInputTokensFor + "shared"), get(gent.SCOutputTokensFor + "shared"),
			get(gent.SCTotalTokensFor + "shared")},
		first: pair("one"), second: pair("two"), custom: get("app:work"),
	}
}

func TestStatsAcrossAcceptedTurns(t *testing.T) {
	type input struct{ snapshot string }
	type expected struct {
		run, turn usageReading
		gauge     float64
		models    []gent.StatModel
		usage     modelTotals
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	read := func(stats gent.StatsReader) expected {
		return expected{readUsage(stats.GetCounter), readUsage(stats.GetTurnCounter),
			stats.GetGauge("app:progress"), stats.Models(), readModelTotals(stats)}
	}
	one := gent.StatModel{Provider: "one", Name: "shared"}
	two := gent.StatModel{Provider: "two", Name: "shared"}
	both := []gent.StatModel{one, two}
	first := tokenCounts{1000, 300, 100, 1100}
	second := tokenCounts{700, 200, 70, 770}
	third := tokenCounts{500, 100, 50, 550}
	firstTurn := usageReading{first, first, first, tokenCounts{}, 1}
	original := []gent.ModelUsage{first.usage(one)}
	reset := []gent.ModelUsage{{Provider: "one", Model: "shared"}}
	empty := expected{usage: modelTotals{byProvider: gent.ModelUsagesByProvider{},
		turnByProvider: gent.ModelUsagesByProvider{}}}
	firstOnly := gent.ModelUsagesByProvider{"one": {"shared": first.tokens()}}
	newTurn := gent.ModelUsagesByProvider{"one": {"shared": {}}}
	// The second provider reports once, after NewTurn and before the pause.
	bothProviders := func(counts tokenCounts) gent.ModelUsagesByProvider {
		return gent.ModelUsagesByProvider{
			"one": {"shared": counts.tokens()},
			"two": {"shared": second.tokens()},
		}
	}
	pausedTotal := tokenCounts{1700, 500, 170, 1870}
	paused := expected{usageReading{pausedTotal, pausedTotal, first, second, 2},
		usageReading{second, second, tokenCounts{}, second, 1}, 2, both,
		modelTotals{[]gent.ModelUsage{first.usage(one), second.usage(two)},
			[]gent.ModelUsage{reset[0], second.usage(two)},
			bothProviders(first), bothProviders(tokenCounts{})}}
	total := tokenCounts{2200, 600, 220, 2420}
	turn := tokenCounts{1200, 300, 120, 1320}
	combined := tokenCounts{1500, 400, 150, 1650}
	finished := expected{usageReading{total, total, combined, second, 3},
		usageReading{turn, turn, third, second, 2}, 3, both,
		modelTotals{[]gent.ModelUsage{combined.usage(one), second.usage(two)},
			[]gent.ModelUsage{third.usage(one), second.usage(two)},
			bothProviders(combined), bothProviders(third)}}
	cases := []testCase{
		{"full batch replay", input{}, finished},
		{"RunStateSnapshot plus tail", input{"first"}, finished},
		{"latest RunStateSnapshot", input{"pause"}, finished},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			codecs := gent.NewCodecRegistry()
			store := &statsRecorder{recoveryStore: &recoveryStore{codecs: codecs}}
			model := func(id gent.StatModel, counts tokenCounts) genttest.Answer {
				return genttest.Answer{Text: "Ready.",
					Call: gent.ModelCall{Provider: id.Provider, Model: id.Name},
					Usage: gent.GenerationInfo{InputTokens: counts.input,
						CachedInputTokens: counts.cached, OutputTokens: counts.output,
						TotalTokens: counts.total, CacheWriteInputTokens: 5,
						ReasoningTokens: 2, ResponseModel: "returned-version"}}
			}
			h := genttest.NewHarness(t, genttest.Script{
				model(one, first), model(two, second), model(one, third),
			})
			loop := contentLoop(func(execCtx *gent.ExecutionContext) (*gent.AgentLoopResult, error) {
				step := execCtx.Stats().GetCounter("app:work")
				request := gent.NewModelCallRequest(gent.NewTask(gent.TextPart("Check.")).Messages)
				id := []string{"first", "second", "third"}[step]
				stream, err := execCtx.GenerateModelStream(gent.DefaultModelId, gent.ModelCall{Id: id}, request)
				if err != nil {
					return nil, err
				}
				defer stream.Close()
				if _, err = stream.Response(); err != nil {
					return nil, err
				}
				execCtx.Stats().IncrCounter("app:work", 1)
				execCtx.Stats().SetGauge("app:progress", float64(step+1))
				if step == 1 {
					execCtx.Stop()
					return nil, execCtx.Context().Err()
				}
				return acceptRootOutput(execCtx, "Done.")
			})
			runner, execCtx := newTestExecution(t, t.Context(), loop,
				&gent.Config{Runtime: h.Runtime(), Codecs: codecs, Recorder: store})
			state := gent.NewRunState(execCtx.RunId())
			assert.Equal(t, empty, read(state.Stats()))
			assert.Equal(t, empty, read(store.view.Runtime.Stats()))
			_, result, err := runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("First.")))
			if !assert.NoError(t, err) || !assert.Equal(t, gent.ExecutionFinished, result.Status) {
				return
			}
			previous := store.view.Runtime.Stats()
			start, snapshot := len(store.batches), store.runStateSnapshot
			_, result, err = runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Second.")))
			if !assert.NoError(t, err) || !assert.Equal(t, gent.ExecutionPaused, result.Status) {
				return
			}
			assert.Equal(t, expected{firstTurn, firstTurn, 1, []gent.StatModel{one},
				modelTotals{original, original, firstOnly, firstOnly}}, read(previous))
			var admission gent.SaveBatch
			if !assert.NoError(t, codecs.Unmarshal(store.batches[start], &admission)) {
				return
			}
			assert.Equal(t, expected{firstTurn, usageReading{}, 0, []gent.StatModel{one},
				modelTotals{original, reset, firstOnly, newTurn}}, read(admission.Runtime.Stats()))
			assert.Equal(t, paused, read(execCtx.Stats()))
			assert.Equal(t, paused, read(store.view.Runtime.Stats()))

			if test.input.snapshot == "" {
				start = 0
			} else {
				if test.input.snapshot == "pause" {
					start, snapshot = len(store.batches), store.runStateSnapshot
				}
				load, err := codecs.UnmarshalRunState(snapshot)
				if !assert.NoError(t, err) || !assert.Equal(t, gent.RunStateReady, load.Status) {
					return
				}
				state = load.State
			}
			for _, row := range store.batches[start:] {
				applied, err := state.ApplyStoredBatch(row, nil, codecs)
				assert.NoError(t, err)
				assert.Equal(t, &gent.ApplyStateResult{Status: gent.ApplyApplied}, applied)
			}
			last := store.batches[len(store.batches)-1]
			applied, err := state.ApplyStoredBatch(last, nil, codecs)
			assert.NoError(t, err)
			assert.Equal(t, &gent.ApplyStateResult{Status: gent.ApplyDuplicate}, applied)
			assert.Equal(t, paused, read(state.Stats()))
			restored, err := runner.Restore(t.Context(), state)
			if !assert.NoError(t, err) || !assert.Equal(t, gent.RestoreReady, restored.Status) {
				return
			}
			defer restored.Context.Release()
			assert.Equal(t, paused, read(restored.Context.Stats()))
			answer, done, err := runner.Continue(restored.Context)
			if !assert.NoError(t, err) {
				return
			}
			assert.Equal(t, "Done.", answer)
			assert.Equal(t, result.TurnId, done.TurnId)
			assert.Equal(t, gent.ExecutionFinished, done.Status)
			assert.Equal(t, test.expected, read(restored.Context.Stats()))

			view := gent.NewRunView(execCtx.RunId())
			for i, row := range store.batches {
				applied, err := view.ApplyStoredBatch(row, nil, codecs)
				assert.NoError(t, err)
				assert.Equal(t, &gent.ApplyStateResult{Status: gent.ApplyApplied}, applied)
				assert.Equal(t, store.counters[i], view.Runtime.Stats().Counters())
				assert.Equal(t, store.gauges[i], view.Runtime.Stats().Gauges())
				assert.Equal(t, store.usage[i], readModelTotals(view.Runtime.Stats()))
			}
			data, err := codecs.Marshal(view)
			if !assert.NoError(t, err) {
				return
			}
			var archive gent.RunView
			if !assert.NoError(t, codecs.Unmarshal(data, &archive)) {
				return
			}
			for _, stats := range []gent.StatsReader{restored.Context.Stats(), archive.Runtime.Stats()} {
				clear(stats.Counters())
				clear(stats.Gauges())
				clear(stats.Models())
				clear(gent.ModelUsages(stats))
				clear(gent.TurnModelUsages(stats))
				clear(gent.UsageByProvider(stats)["one"])
				clear(gent.TurnUsageByProvider(stats)["two"])
				assert.Equal(t, combined.usage(one), gent.UsageFor(stats, one.Provider, one.Name))
				assert.Equal(t, test.expected, read(stats))
			}
		})
	}
}
