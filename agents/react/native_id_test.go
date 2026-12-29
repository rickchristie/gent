package react

import (
	"context"
	"fmt"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/rickchristie/gent/output"
	"github.com/rickchristie/gent/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNativeCallIDStreak(t *testing.T) {
	type input struct {
		between string
		omitID  bool
	}
	type expected struct {
		gauges   []float64
		executed int
		invalid  int
		paused   bool
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	alternating := []float64{1, 0, 1, 0, 1, 0, 1, 0}
	for _, tc := range []testCase{
		{"valid calls", input{between: "{}"}, expected{gauges: alternating, executed: 4}},
		{"assigned IDs", input{"{}", true}, expected{gauges: alternating, executed: 4}},
		{"invalid arguments", input{between: "{"}, expected{gauges: alternating, invalid: 4}},
		{"only duplicates", input{}, expected{gauges: []float64{1, 2, 3}, paused: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var responses []*gent.ModelCallResponse
			add := func(calls ...gent.ContentPart) {
				responses = append(responses, nativeTestResponse(&gent.ContentChoice{
					Completion: gent.ModelCompletion{Status: gent.ModelStatusToolCalls},
					Parts:      calls,
				}))
			}
			for i := range 4 {
				id := fmt.Sprintf("duplicate-%d", i)
				add(nativeTestCall(id, "lookup", "{}"), nativeTestCall(id, "lookup", "{}"))
				if tc.input.between != "" {
					id = fmt.Sprintf("valid-%d", i)
					if tc.input.omitID {
						id = ""
					}
					add(nativeTestCall(id, "lookup", tc.input.between))
				}
			}
			model := newMockModel(append(responses, nativeTestResponse(answerChoice("Done.")))...)
			calls := 0
			chain := toolchain.New().RegisterTool(gent.DefineTool("lookup",
				func(context.Context, gent.LoopData, map[string]any) (*gent.ToolExecutionResponse, error) {
					calls++
					return capturedToolResponse("found", nil)
				}).Description("Look up a record").ParameterSchema(nil).MustBuild())
			store := &testRecorder{}
			loop := NewLoop(gent.DefaultModelId, output.NewTextOutput())
			runner, execCtx := newTestExecution(t, loop, &gent.Config{
				Runtime: tt.Runtime(model), Recorder: store, ToolChain: chain, Limits: gent.DefaultLimits(),
			})
			value, result, err := runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Look up.")))
			require.NoError(t, err)
			key := gent.SGToolchainParseErrorConsecutive
			var gauges []float64
			for _, batch := range store.batches {
				if batch.Checkpoint.Phase == gent.PhaseIterationCompleted {
					gauges = append(gauges, batch.Runtime.Stats().GetGauge(key))
				}
			}
			assert.Equal(t, tc.expected.gauges, gauges)
			assert.Equal(t, tc.expected.executed, calls)
			stats := store.view.Runtime.Stats()
			assert.Equal(t, 4, stats.GetCounter(gent.SCToolchainParseErrorTotal))
			assert.Equal(t, tc.expected.invalid, stats.GetCounter(gent.SCToolCallsInvalidArgumentsTotal))
			if tc.expected.paused {
				assert.Equal(t, "", value)
				assert.Equal(t, &gent.ExecutionResult{Status: gent.ExecutionPaused,
					TurnId: execCtx.TurnId(), TerminationReason: gent.TerminationLimitExceeded,
					ExceededLimit: &gent.LimitExceeded{MatchedKey: key, CurrentValue: 4,
						Limit: &gent.Limit{Type: gent.LimitExactKey, Key: key, MaxValue: 3}},
				}, result)
				return
			}
			assert.Equal(t, "Done.", value)
			assert.Equal(t, &gent.ExecutionResult{Status: gent.ExecutionFinished,
				TurnId: execCtx.TurnId(), TerminationReason: gent.TerminationSuccess,
				Output: []gent.ContentPart{gent.TextPart("Done.")}}, result)
		})
	}
}
