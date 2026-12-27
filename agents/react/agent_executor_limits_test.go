package react

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/rickchristie/gent/output"
	"github.com/rickchristie/gent/toolchain"
	"github.com/stretchr/testify/assert"
)

type limitModel struct {
	kind  string
	calls int
}

func (*limitModel) ModelName() string { return "limit-model" }
func (*limitModel) Provider() string  { return "limit-provider" }
func (m *limitModel) GenerateContentStream(
	_ context.Context, _ *gent.ModelCallRequest,
) (gent.Stream, error) {
	m.calls++
	name, args := "work", "{}"
	if m.kind == "parse" {
		args = "{"
	}
	if m.kind == "code" {
		name, args = "run_code", `{"code":"throw new Error('failed');"}`
	}
	choice := &gent.ContentChoice{Completion: gent.ModelCompletion{
		Status: gent.ModelStatusToolCalls,
	}, Parts: []gent.ContentPart{&gent.ModelToolCallRequest{ID: fmt.Sprint(m.calls),
		Type: "function", FunctionCall: &gent.FunctionCall{Name: name, Arguments: args}}}}
	if m.kind == "answer" {
		choice = answerChoice("invalid JSON")
	}
	if m.kind == "custom" {
		choice = answerChoice(`{}`)
	}
	return gent.NewCompletedStream(&gent.ModelCallResponse{Choices: []*gent.ContentChoice{choice},
		Info: &gent.GenerationInfo{InputTokens: 10, CachedInputTokens: 4,
			OutputTokens: 5, TotalTokens: 15}}, nil), nil
}

// Exercise limits through real native plans and the JavaScript bridge. Format and section
// parsers have independent tests because native agents do not parse a text action envelope.
func TestAgent_NativeLimits(t *testing.T) {
	type input struct {
		key       gent.StatKey
		kind      string
		increment float64
		gauge     bool
	}
	type expected struct {
		reason    gent.TerminationReason
		iteration int
		value     float64
		err       error
	}
	type testCase struct {
		name  string
		input input
	}
	cases := []testCase{
		{"iterations", input{gent.SCIterations, "tool", 1, false}},
		{"input", input{gent.SCInputTokens, "tool", 10, false}},
		{"cached input", input{gent.SCCachedInputTokens, "tool", 4, false}},
		{"output", input{gent.SCOutputTokens, "tool", 5, false}},
		{"total", input{gent.SCTotalTokens, "tool", 15, false}},
		{"model input", input{gent.SCInputTokensFor + "limit-model", "tool", 10, false}},
		{"model cached input", input{gent.SCCachedInputTokensFor + "limit-model", "tool", 4, false}},
		{"model output", input{gent.SCOutputTokensFor + "limit-model", "tool", 5, false}},
		{"model total", input{gent.SCTotalTokensFor + "limit-model", "tool", 15, false}},
		{"provider input",
			input{gent.InputTokensFor("limit-provider", "limit-model"), "tool", 10, false}},
		{"provider cached input",
			input{gent.CachedInputTokensFor("limit-provider", "limit-model"), "tool", 4, false}},
		{"provider output",
			input{gent.OutputTokensFor("limit-provider", "limit-model"), "tool", 5, false}},
		{"provider total",
			input{gent.TotalTokensFor("limit-provider", "limit-model"), "tool", 15, false}},
		{"tools", input{gent.SCToolCalls, "tool", 1, false}},
		{"named tools", input{gent.SCToolCallsFor + "work", "tool", 1, false}},
		{"tool errors", input{gent.SCToolCallsErrorTotal, "error", 1, false}},
		{"named tool errors", input{gent.SCToolCallsErrorFor + "work", "error", 1, false}},
		{"consecutive tool errors", input{gent.SGToolCallsErrorConsecutive, "error", 1, true}},
		{"consecutive named errors",
			input{gent.SGToolCallsErrorConsecutiveFor + "work", "error", 1, true}},
		{"argument parse errors", input{gent.SCToolCallsInvalidArgumentsTotal, "parse", 1, false}},
		{"named argument errors", input{gent.SCToolCallsInvalidArgumentsFor + "work", "parse", 1, false}},
		{"answer parse errors", input{gent.SCOutputLocalRejectedTotal, "answer", 1, false}},
		{"consecutive answer errors", input{gent.SGOutputLocalRejectedConsecutive, "answer", 1, true}},
		{"output rejection", input{gent.SCOutputRejectedTotal, "answer", 1, false}},
		{"consecutive rejection", input{gent.SGOutputRejectedConsecutive, "answer", 1, true}},
		{"custom rejection", input{gent.SCOutputCustomRejectedTotal, "custom", 1, false}},
		{"custom named rejection", input{gent.SCOutputCustomRejectedBy + "rule", "custom", 1, false}},
		{
			"custom consecutive rejection",
			input{gent.SGOutputCustomRejectedConsecutive, "custom", 1, true},
		},
		{"code executions", input{gent.SCCodeExecutions, "code", 1, false}},
		{"code errors", input{gent.SCCodeExecutionsError, "code", 1, false}},
		{"consecutive code errors", input{gent.SGCodeExecutionsErrorConsecutive, "code", 1, true}},
	}
	for _, test := range cases {
		for _, stop := range []int{1, 3} {
			t.Run(fmt.Sprintf("%s/iteration %d", test.name, stop), func(t *testing.T) {
				model := &limitModel{kind: test.input.kind}
				chain := toolchain.New().RegisterTool(gent.DefineTool("work",
					func(context.Context, gent.LoopData, map[string]any) (*gent.ToolExecutionResponse, error) {
						if test.input.kind == "error" {
							return capturedToolResponse("", errors.New("failed"))
						}
						return capturedToolResponse("done", nil)
					}).Description("Do work").ParameterSchema(nil).MustBuild())
				if test.input.kind == "code" {
					chain = toolchain.NewJsToolChainWrapper(chain)
				}
				out, err := output.NewJsonOutput[map[string]string]()
				if !assert.NoError(t, err) {
					return
				}
				if test.input.kind == "custom" {
					out.SetCustomValidator("rule", func(*gent.ExecutionContext, map[string]string) (
						*gent.OutputValidationResult, error,
					) {
						return &gent.OutputValidationResult{Steering: []gent.ContentPart{
							gent.TextContent{Text: "Return an approved result."}}}, nil
					})
				}
				agent := NewLoop(gent.DefaultModelId, out)
				threshold := float64(stop-1) * test.input.increment
				if test.input.key == gent.SCIterations {
					threshold = float64(stop)
				}
				limit := gent.Limit{Type: gent.LimitExactKey, Key: test.input.key, MaxValue: threshold}
				runner, execCtx := newTestExecution(t, agent, &gent.Config{
					Runtime:   tt.Runtime(model),
					ToolChain: chain, Limits: []gent.Limit{limit},
				})
				_, result, err := runner.NewTurn(execCtx,
					gent.NewTask(gent.TextPart("Continue to use the tool.")))
				if !assert.NoError(t, err) {
					return
				}
				value := float64(execCtx.Stats().GetCounter(test.input.key))
				if test.input.gauge {
					value = execCtx.Stats().GetGauge(test.input.key)
				}
				want := expected{gent.TerminationLimitExceeded, stop, float64(stop) * test.input.increment, nil}
				assert.Equal(t, want, expected{result.TerminationReason, execCtx.Iteration(), value, err})
				assert.Equal(t, &gent.ExecutionResult{Status: gent.ExecutionPaused,
					TurnId: execCtx.TurnId(), TerminationReason: gent.TerminationLimitExceeded,
					ExceededLimit: &gent.LimitExceeded{Limit: &limit, MatchedKey: test.input.key,
						CurrentValue: value},
				}, result)
			})
		}
	}
}

func TestAgent_NativePrefixLimit(t *testing.T) {
	type input struct {
		failures bool
		key      gent.StatKey
	}
	type expected struct {
		alpha, beta int
		iterations  int
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	cases := []testCase{
		{"calls", input{false, gent.SCToolCallsFor}, expected{1, 3, 4}},
		{"errors", input{true, gent.SCToolCallsErrorFor}, expected{1, 3, 4}},
		{"invalid arguments", input{false, gent.SCToolCallsInvalidArgumentsFor}, expected{1, 3, 4}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			var responses []*gent.ModelCallResponse
			for i, name := range []string{"alpha", "beta", "beta", "beta"} {
				args := "{}"
				if test.input.key == gent.SCToolCallsInvalidArgumentsFor {
					args = "{"
				}
				choice := &gent.ContentChoice{Completion: gent.ModelCompletion{
					Status: gent.ModelStatusToolCalls,
				}, Parts: []gent.ContentPart{
					nativeTestCall(fmt.Sprint(i), name, args),
				}}
				responses = append(responses, nativeTestResponse(choice))
			}
			model := newMockModel(responses...)
			agent := NewLoop(gent.DefaultModelId, output.NewTextOutput())
			chain := toolchain.New()
			for _, name := range []string{"alpha", "beta"} {
				chain.RegisterTool(gent.DefineTool(name, func(context.Context, gent.LoopData, map[string]any) (
					*gent.ToolExecutionResponse, error,
				) {
					if test.input.failures {
						return capturedToolResponse("", errors.New("failed"))
					}
					return capturedToolResponse("done", nil)
				}).Description("Do work").ParameterSchema(nil).MustBuild())
			}
			limit := gent.Limit{Type: gent.LimitKeyPrefix, Key: test.input.key, MaxValue: 2}
			recorder := &testRecorder{}
			runner, execCtx := newTestExecution(t, agent, &gent.Config{
				Runtime:   tt.Runtime(model),
				ToolChain: chain, Limits: []gent.Limit{limit}, Recorder: recorder,
			})
			_, result, err := runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Use both tools.")))
			assert.NoError(t, err)
			assert.Equal(t, &gent.ExecutionResult{Status: gent.ExecutionPaused,
				TurnId: execCtx.TurnId(), TerminationReason: gent.TerminationLimitExceeded,
				ExceededLimit: &gent.LimitExceeded{Limit: &limit,
					MatchedKey: test.input.key + "beta", CurrentValue: 3},
			}, result)
			assert.Equal(t, test.expected, expected{execCtx.Stats().GetCounter(test.input.key + "alpha"),
				execCtx.Stats().GetCounter(test.input.key + "beta"), execCtx.Iteration()})
			var keys []gent.StatKey
			for _, event := range recorder.view.Activity {
				if exceeded, ok := event.Payload.(*gent.LimitExceededEvent); ok {
					keys = append(keys, exceeded.MatchedKey)
				}
			}
			assert.Equal(t, []gent.StatKey{test.input.key + "beta"}, keys)
		})
	}
}
func (m *limitModel) PrepareRequest(execCtx *gent.ExecutionContext,
	request *gent.ModelCallRequest, chain gent.ToolChain,
) (*gent.ModelCallRequest, error) {
	return gent.PrepareModelRequest(execCtx, request, chain)
}
