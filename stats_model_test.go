package gent_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/stretchr/testify/assert"
)

// Freeze a response while another operation takes a checkpoint. The first save must not
// contain a charge whose model_call_finished event only appears in a later batch.
func TestModelCountersShareTheResponseSavepoint(t *testing.T) {
	release := make(chan struct{})
	gate := &checkpointAdmissionGate{entered: make(chan struct{}), ended: release}
	store := &recoveryStore{codecs: gent.NewCodecRegistry()}
	err := store.codecs.Register(checkpointAdmissionMarker(0), &checkpointAdmissionCodec{gate})
	if !assert.NoError(t, err) {
		return
	}
	loop := contentLoop(func(execCtx *gent.ExecutionContext) (*gent.AgentLoopResult, error) {
		gate.armed.Store(true)
		done := make(chan struct{})
		go func() {
			defer close(done)
			usage := &gent.GenerationInfo{InputTokens: 9, CachedInputTokens: 4, OutputTokens: 3,
				RawGenerationInfo: map[string]any{"marker": checkpointAdmissionMarker(1)}}
			execCtx.PublishAfterModelCall("shared", &gent.ModelCallRequest{},
				&gent.ModelCallResponse{Info: usage}, 0, nil, gent.WithModelProvider("one"))
		}()
		select {
		case <-done:
			return nil, errors.New("response was not frozen through its registered codec")
		case <-gate.entered:
		}
		err := execCtx.CommitCheckpoint(gent.PhaseIterationReady)
		close(release)
		<-done
		if err != nil {
			return nil, err
		}
		return acceptRootOutput(execCtx, "Ready.")
	})
	runner, execCtx := newTestExecution(t, t.Context(), loop,
		&gent.Config{Codecs: store.codecs, Recorder: store})
	_, _, err = runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Check.")))
	if !assert.NoError(t, err) {
		return
	}
	accepted := 0
	for _, data := range store.batches {
		var batch gent.SaveBatch
		if !assert.NoError(t, store.codecs.Unmarshal(data, &batch)) {
			return
		}
		for _, event := range batch.Events {
			if _, ok := event.Payload.(*gent.AfterModelCallEvent); ok {
				accepted++
			}
		}
		tokens := tokenCounts{9 * accepted, 4 * accepted, 3 * accepted, 12 * accepted}
		assert.Equal(t, usageReading{all: tokens, byName: tokens, first: tokens},
			readUsage(batch.Runtime.Stats().GetCounter))
	}
	assert.Equal(t, 1, accepted)
}

func TestStatModelIdentity(t *testing.T) {
	type input struct {
		provider, name string
		info           *gent.GenerationInfo
		err            error
	}
	type expected struct {
		model  gent.StatModel
		tokens tokenCounts
	}
	type testCase struct {
		input    input
		expected expected
	}
	// These pairs collide with plain delimiter concatenation or an unescaped provider. Count
	// a response with usage on failure, and list a known model even with no reported usage.
	cases := []testCase{
		{input{"", "local", nil, nil}, expected{gent.StatModel{Name: "local"}, tokenCounts{}}},
		{input{"a", "b/c", &gent.GenerationInfo{InputTokens: 7, CachedInputTokens: 4}, nil},
			expected{gent.StatModel{Provider: "a", Name: "b/c"}, tokenCounts{7, 4, 0, 7}}},
		{input{"a", "b:c", &gent.GenerationInfo{InputTokens: 10, OutputTokens: 1}, nil},
			expected{gent.StatModel{Provider: "a", Name: "b:c"}, tokenCounts{10, 0, 1, 11}}},
		{input{"a%2Fb", "c", &gent.GenerationInfo{InputTokens: 5}, nil},
			expected{gent.StatModel{Provider: "a%2Fb", Name: "c"}, tokenCounts{5, 0, 0, 5}}},
		{input{"a/b", "c", &gent.GenerationInfo{InputTokens: 1, OutputTokens: 3}, nil},
			expected{gent.StatModel{Provider: "a/b", Name: "c"}, tokenCounts{1, 0, 3, 4}}},
		{input{"a:b", "c", &gent.GenerationInfo{InputTokens: 2}, errors.New("incomplete")},
			expected{gent.StatModel{Provider: "a:b", Name: "c"}, tokenCounts{2, 0, 0, 2}}},
	}
	store := &recoveryStore{codecs: gent.NewCodecRegistry()}
	loop := contentLoop(func(execCtx *gent.ExecutionContext) (*gent.AgentLoopResult, error) {
		for i := len(cases) - 1; i >= 0; i-- {
			in := cases[i].input
			execCtx.PublishAfterModelCall(in.name, &gent.ModelCallRequest{},
				&gent.ModelCallResponse{Info: in.info}, 0, in.err, gent.WithModelProvider(in.provider))
		}
		return acceptRootOutput(execCtx, "Ready.")
	})
	runner, execCtx := newTestExecution(t, t.Context(), loop,
		&gent.Config{Codecs: store.codecs, Recorder: store})
	_, _, err := runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Check.")))
	if !assert.NoError(t, err) {
		return
	}
	var want []expected
	var usage []gent.ModelUsage
	for _, test := range cases {
		want = append(want, test.expected)
		usage = append(usage, test.expected.tokens.usage(test.expected.model))
	}
	for _, stats := range []gent.StatsReader{execCtx.Stats(), store.view.Runtime.Stats()} {
		assert.Equal(t, usage, gent.ModelUsages(stats))
		assert.Equal(t, usage, gent.TurnModelUsages(stats))
		for _, row := range usage {
			assert.Equal(t, row, gent.UsageFor(stats, row.Provider, row.Model))
		}
		var actual []expected
		for _, model := range stats.Models() {
			p, m := model.Provider, model.Name
			actual = append(actual, expected{model, tokenCounts{
				stats.GetCounter(gent.InputTokensFor(p, m)),
				stats.GetCounter(gent.CachedInputTokensFor(p, m)),
				stats.GetCounter(gent.OutputTokensFor(p, m)),
				stats.GetCounter(gent.TotalTokensFor(p, m)),
			}})
		}
		assert.Equal(t, want, actual)
	}
}

// A reader supplied by an application can have many unrelated models. A single lookup
// must not ask it to enumerate all pairs or copy its counter map.
type usageReader struct {
	gent.StatsReader
	scans int
}

func (r *usageReader) Models() []gent.StatModel {
	r.scans++
	return r.StatsReader.Models()
}

func (r *usageReader) Counters() map[string]int {
	r.scans++
	return r.StatsReader.Counters()
}

func TestModelUsageLookup(t *testing.T) {
	type input struct{ provider, model string }
	type expected struct {
		row   gent.ModelUsage
		scans int
	}
	type testCase struct {
		input    input
		expected expected
	}
	stats := gent.NewExecutionStats()
	stats.IncrCounter(gent.InputTokensFor("edge/eu", "test"), 19)
	stats.IncrCounter(gent.CachedInputTokensFor("edge/eu", "test"), 5)
	stats.IncrCounter(gent.OutputTokensFor("edge/eu", "test"), 3)
	row := gent.ModelUsage{Provider: "edge/eu", Model: "test", InputTokens: 19,
		CachedInputTokens: 5, OutputTokens: 3}
	for _, test := range []testCase{
		{input{"edge/eu", "test"}, expected{row, 0}},
		{input{"edge", "eu/test"}, expected{gent.ModelUsage{Provider: "edge", Model: "eu/test"}, 0}},
	} {
		reader := &usageReader{StatsReader: stats}
		got := gent.UsageFor(reader, test.input.provider, test.input.model)
		assert.Equal(t, test.expected, expected{got, reader.scans})
	}
	reader := &usageReader{StatsReader: stats}
	assert.Equal(t, []gent.ModelUsage{row}, gent.ModelUsages(reader))
	assert.Equal(t, []gent.ModelUsage{row}, gent.TurnModelUsages(reader))
}

// Reading a live measurement can race with a completion. All three fields must come from
// the same side of that update. Each helper takes its own reading.
func TestModelUsageDuringCompletion(t *testing.T) {
	const calls = 32
	row := func(count int) gent.ModelUsage {
		return gent.ModelUsage{Provider: "local", Model: "policy", InputTokens: 9 * count,
			CachedInputTokens: 4 * count, OutputTokens: 3 * count}
	}
	loop := contentLoop(func(execCtx *gent.ExecutionContext) (*gent.AgentLoopResult, error) {
		publish := func() {
			info := &gent.GenerationInfo{InputTokens: 9, CachedInputTokens: 4, OutputTokens: 3}
			execCtx.PublishAfterModelCall("policy", &gent.ModelCallRequest{},
				&gent.ModelCallResponse{Info: info}, 0, nil, gent.WithModelProvider("local"))
		}
		publish()
		stats := execCtx.Stats()
		first := gent.ModelUsages(stats)
		for i := 1; i < calls; i++ {
			done := make(chan struct{})
			go func() {
				defer close(done)
				publish()
			}()
			run := gent.ModelUsages(stats)
			turn := gent.TurnModelUsages(stats)
			one := gent.UsageFor(stats, "local", "policy")
			<-done
			before, after := []gent.ModelUsage{row(i)}, []gent.ModelUsage{row(i + 1)}
			for _, got := range [][]gent.ModelUsage{run, turn, {one}} {
				if !slices.Equal(got, before) {
					assert.Equal(t, after, got)
					before = after
				}
			}
		}
		assert.Equal(t, []gent.ModelUsage{row(1)}, first)
		return acceptRootOutput(execCtx, "Ready.")
	})
	runner, execCtx := newTestExecution(t, t.Context(), loop, &gent.Config{})
	answer, result, err := runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Check.")))
	if !assert.NoError(t, err) {
		return
	}
	assert.Equal(t, "Ready.", answer)
	assert.Equal(t, gent.ExecutionFinished, result.Status)
	assert.Equal(t, []gent.ModelUsage{row(calls)}, gent.ModelUsages(execCtx.Stats()))
}

func TestCachedInputLimits(t *testing.T) {
	type input struct{ limit gent.Limit }
	type expected struct {
		key       gent.StatKey
		iteration int
		value     float64
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	prefix := gent.SCCachedInputTokensFor
	pair := gent.CachedInputTokensFor("two", "shared")
	for _, test := range []testCase{
		{"model prefix first", input{gent.Limit{Key: prefix, Type: gent.LimitKeyPrefix}},
			expected{prefix + "shared", 1, 4}},
		{"model prefix later", input{gent.Limit{Key: prefix, Type: gent.LimitKeyPrefix, MaxValue: 4}},
			expected{prefix + "other", 3, 6}},
		{"same model other provider", input{gent.Limit{Key: pair, Type: gent.LimitExactKey}},
			expected{pair, 4, 1}},
	} {
		t.Run(test.name, func(t *testing.T) {
			loop := contentLoop(func(execCtx *gent.ExecutionContext) (*gent.AgentLoopResult, error) {
				provider, name, cached := "one", "other", 3
				switch execCtx.Iteration() {
				case 1:
					name, cached = "shared", 4
				case 4:
					provider, name, cached = "two", "shared", 1
				case 5:
					return nil, errors.New("limit did not pause the turn")
				}
				execCtx.PublishAfterModelCall(name, &gent.ModelCallRequest{},
					&gent.ModelCallResponse{Info: &gent.GenerationInfo{
						InputTokens: 10, CachedInputTokens: cached,
					}}, 0, nil, gent.WithModelProvider(provider))
				return &gent.AgentLoopResult{Action: gent.LAContinue}, nil
			})
			runner, execCtx := newTestExecution(t, t.Context(), loop,
				&gent.Config{Limits: []gent.Limit{test.input.limit}})
			value, result, err := runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Check.")))
			assert.NoError(t, err)
			assert.Equal(t, "", value)
			assert.Equal(t, test.expected.iteration, execCtx.Iteration())
			assert.Equal(t, &gent.ExecutionResult{Status: gent.ExecutionPaused,
				TurnId: execCtx.TurnId(), TerminationReason: gent.TerminationLimitExceeded,
				ExceededLimit: &gent.LimitExceeded{Limit: &test.input.limit,
					MatchedKey: test.expected.key, CurrentValue: test.expected.value},
			}, result)
		})
	}
}
