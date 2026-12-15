package genttest_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The application owns routing and fallback. The same loop runs with either runtime.
type workflow func(*gent.ExecutionContext) (string, error)

func (workflow) Output() gent.Output[string] { return output.NewTextOutput() }

func (w workflow) Next(execCtx *gent.ExecutionContext) (*gent.AgentLoopResult, error) {
	value, err := w(execCtx)
	if err != nil {
		return nil, err
	}
	return gent.AcceptOutput(execCtx, &gent.OutputResult[string]{
		Accepted: true, Value: value, Content: []gent.ContentPart{gent.TextPart(value)},
	}, nil)
}

func ask(execCtx *gent.ExecutionContext, role, call, prompt string) (string, error) {
	req := gent.NewModelCallRequest(gent.NewTask(gent.TextPart(prompt)).Messages)
	stream, err := execCtx.GenerateModelStream(role, gent.ModelCall{Id: call}, req)
	if err != nil {
		return "", err
	}
	defer stream.Close()
	response, err := stream.Response()
	if err != nil {
		return "", err
	}
	return gent.ContentText(response.Choices[0].CandidateContent()), nil
}

func TestApplicationRouting(t *testing.T) {
	unavailable := errors.New("provider unavailable")
	loop := workflow(func(execCtx *gent.ExecutionContext) (string, error) {
		plan, err := ask(execCtx, "fast", "plan", "Plan")
		if err != nil || plan == "Simple" {
			return plan, err
		}
		review, err := ask(execCtx, "expert", "review", plan)
		if errors.Is(err, unavailable) {
			return ask(execCtx, "fast", "fallback", plan)
		}
		if err != nil {
			return "", err
		}
		return ask(execCtx, "fast", "finish", review)
	})
	type input struct {
		fast, expert genttest.Script
	}
	type expected struct {
		answer  string
		roles   []string
		prompts []string
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	simple := genttest.Answer{Text: "Simple"}
	plan := genttest.Answer{Text: "Plan A"}
	done := genttest.Answer{Text: "Done"}
	for _, tc := range []testCase{
		{"simple", input{genttest.Script{simple}, nil},
			expected{"Simple", []string{"fast"}, []string{"Plan"}}},
		{"review", input{genttest.Script{plan, done}, genttest.Script{genttest.Answer{Text: "Review A"}}},
			expected{"Done", []string{"fast", "expert", "fast"}, []string{"Plan", "Review A"}}},
		{"fallback", input{genttest.Script{plan, done},
			genttest.Script{genttest.ModelError{Err: unavailable}}},
			expected{"Done", []string{"fast", "expert", "fast"}, []string{"Plan", "Plan A"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := genttest.NewHarness(t)
			h.ForModel("fast").Respond(tc.in.fast...)
			h.ForModel("expert").Respond(tc.in.expert...)
			runner := executor.NewRunner(loop, &gent.Config{Runtime: h.Runtime()})
			answer, result, err := runner.Run(t.Context(), "route", gent.NewTask(gent.TextPart("Start")))
			require.NoError(t, err)
			assert.Equal(t, tc.want.answer, answer)
			assert.Equal(t, gent.ExecutionFinished, result.Status)
			h.AssertOperations(t, genttest.NewTurnCall)
			h.AssertModelCallOrder(t, tc.want.roles...)
			h.AssertModelCalls(t, "expert", len(tc.in.expert))
			h.AssertAllResponsesUsed(t)
			var messages [][]*gent.ModelMessage
			for _, prompt := range tc.want.prompts {
				messages = append(messages, gent.NewTask(gent.TextPart(prompt)).Messages)
			}
			var got [][]*gent.ModelMessage
			for _, request := range h.ModelRequests("fast") {
				got = append(got, request.Messages)
			}
			assert.Equal(t, messages, got)
		})
	}
}

func TestConcurrentKeyedCalls(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	h := genttest.NewHarness(t)
	role := h.ForModel("reviewer")
	role.ForCall("order").Respond(genttest.Answer{Text: "Order accepted"})
	role.ForCall("payment").Respond(genttest.Answer{Text: "Payment declined"})
	gate := role.ForCall("order").At(genttest.BeforeModelCall(1)).Hold()
	type reply struct {
		answer string
		err    error
	}
	loop := workflow(func(execCtx *gent.ExecutionContext) (string, error) {
		first := make(chan reply, 1)
		go func() {
			answer, err := ask(execCtx, "reviewer", "order", "Order")
			first <- reply{answer, err}
		}()
		if err := gate.Wait(ctx); err != nil {
			gate.Release()
			<-first
			return "", err
		}
		payment, err := ask(execCtx, "reviewer", "payment", "Payment")
		gate.Release()
		order := <-first
		return order.answer + " / " + payment, errors.Join(err, order.err)
	})
	runner := executor.NewRunner(loop, &gent.Config{Runtime: h.Runtime()})
	answer, result, err := runner.Run(ctx, "review", gent.NewTask(gent.TextPart("Review both")))
	require.NoError(t, err)
	assert.Equal(t, "Order accepted / Payment declined", answer)
	assert.Equal(t, gent.ExecutionFinished, result.Status)
	h.AssertModelCalls(t, "reviewer", 2)
	h.AssertAllResponsesUsed(t)
}

func TestRuntimeBindings(t *testing.T) {
	registry := gent.ModelRegistry{"route": tt.NewMockModel().WithName("one").AddResponse("A", 3, 1)}
	first := gent.NewRuntime(registry)
	registry["route"] = tt.NewMockModel().WithName("two").AddResponse("B", 7, 2)
	second := gent.NewRuntime(registry)
	delete(registry, "route")
	loop := react.NewLoop("route", output.NewTextOutput())
	type input struct{ runtime *gent.Runtime }
	type expected struct {
		answer string
		tokens int
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []testCase{
		{"original", input{first}, expected{"A", 3}},
		{"replacement", input{second}, expected{"B", 7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := executor.NewRunner(loop, &gent.Config{Runtime: tc.in.runtime})
			execCtx, err := runner.NewExecutionContext(t.Context(), "read")
			require.NoError(t, err)
			defer execCtx.Release()
			answer, result, err := runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Read")))
			require.NoError(t, err)
			assert.Equal(t, gent.ExecutionFinished, result.Status)
			assert.Equal(t, tc.want, expected{answer, execCtx.Stats().GetCounter(gent.SCInputTokens)})
		})
	}
}

func TestStrictModelDispatch(t *testing.T) {
	type input struct {
		production bool
		key        string
		steps      genttest.Script
	}
	type expected struct{ failure string }
	type testCase struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []testCase{
		{"missing default", input{production: true}, expected{}},
		{"missing test role", input{},
			expected{`genttest: unregistered model "default" for call "price"`}},
		{"empty", input{steps: genttest.Script{}},
			expected{`genttest: model "default" exhausted 0 responses before call "price"`}},
		{"wrong call", input{key: "stock", steps: genttest.Script{genttest.Answer{Text: "unused"}}},
			expected{`genttest: model "default" has no script for call "price"`}},
		{"fixture step", input{steps: genttest.Script{genttest.Stop{}}},
			expected{`genttest: model "default" step 0 (genttest.Stop) is only for Record`}},
		{"fake result", input{
			steps: genttest.Script{genttest.ToolCall{Name: "price", Err: errors.New("x")}},
		},
			expected{`genttest: supply tool "price" through Config.ToolChain`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := genttest.NewHarness(t)
			if tc.in.steps != nil {
				s := h.ForModel(gent.DefaultModelId)
				if tc.in.key != "" {
					s = s.ForCall(tc.in.key)
				}
				s.Respond(tc.in.steps...)
			}
			runtime := h.Runtime()
			if tc.in.production {
				runtime = gent.NewRuntime(nil)
			}
			var cause error
			loop := workflow(func(execCtx *gent.ExecutionContext) (string, error) {
				_, cause = ask(execCtx, gent.DefaultModelId, "price", "How much?")
				return "", cause
			})
			runner := executor.NewRunner(loop, &gent.Config{Runtime: runtime})
			execCtx, err := runner.NewExecutionContext(t.Context(), "quote")
			require.NoError(t, err)
			defer execCtx.Release()
			value, result, err := runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Quote")))
			require.Error(t, err)
			assert.ErrorIs(t, err, cause)
			want := tc.want.failure
			if tc.in.production {
				want = fmt.Sprintf(`gent: model "default" is not registered for call "price" in run %q turn %q`,
					execCtx.RunId(), execCtx.TurnId())
			}
			assert.EqualError(t, cause, want)
			assert.Nil(t, result)
			assert.Equal(t, "", value)
			h.AssertModelCalls(t, gent.DefaultModelId, 0)
		})
	}
}

func TestConcurrentConversationsShareOnlyBindings(t *testing.T) {
	h := genttest.NewHarness(t, genttest.Script{
		genttest.Answer{Text: "One"}, genttest.Answer{Text: "Two"},
	})
	loop := react.NewLoop(gent.DefaultModelId, output.NewTextOutput())
	runner := executor.NewRunner(loop, &gent.Config{Runtime: h.Runtime()})
	type conversation struct {
		answers []string
		err     error
	}
	done := make(chan conversation, 2)
	ctx := t.Context()
	for range 2 {
		go func() {
			execCtx, err := runner.NewExecutionContext(ctx, "chat")
			if err != nil {
				done <- conversation{err: err}
				return
			}
			var answers []string
			for _, text := range []string{"Start", "Next"} {
				answer, _, err := runner.NewTurn(execCtx, gent.NewTask(gent.TextPart(text)))
				if err != nil {
					execCtx.Release()
					done <- conversation{err: err}
					return
				}
				answers = append(answers, answer)
			}
			execCtx.Release()
			done <- conversation{answers: answers}
		}()
	}
	for range 2 {
		assert.Equal(t, conversation{answers: []string{"One", "Two"}}, <-done)
	}
	h.AssertModelCalls(t, gent.DefaultModelId, 4)
	h.AssertAllResponsesUsed(t)
}

func TestModelFreeLoop(t *testing.T) {
	loop := workflow(func(*gent.ExecutionContext) (string, error) { return "Local", nil })
	runner := executor.NewRunner(loop, &gent.Config{})
	answer, result, err := runner.Run(t.Context(), "local", gent.NewTask(gent.TextPart("Start")))
	require.NoError(t, err)
	assert.Equal(t, gent.ExecutionFinished, result.Status)
	assert.Equal(t, "Local", answer)
}

func TestHarnessUsesEffectiveRequestAndLimits(t *testing.T) {
	out, err := output.NewJsonOutput[policyDecision]()
	require.NoError(t, err)
	h := genttest.NewHarness(t)
	h.ForModel("review").Respond(genttest.Answer{
		Text: `{"id":"wrong"}`, Call: gent.ModelCall{Provider: "xai", Model: "grok-4.7"},
	})
	limit := gent.Limit{Type: gent.LimitExactKey, Key: gent.SCIterations, MaxValue: 1}
	hooks := &gent.Hooks{
		BeforeModelCall: func(_ context.Context, event *gent.BeforeModelCallEvent) error {
			event.Request.Messages = gent.NewTask(gent.TextPart("Edited")).Messages
			return nil
		},
	}
	runner := executor.NewRunner(react.NewLoop("review", out), &gent.Config{
		Runtime: h.Runtime(), Hooks: hooks, Limits: []gent.Limit{limit},
	})
	execCtx, err := runner.NewExecutionContext(t.Context(), "review")
	require.NoError(t, err)
	defer execCtx.Release()
	task := gent.NewTask(gent.TextPart("Original"))
	value, result, err := runner.NewTurn(execCtx, task)
	require.NoError(t, err)
	assert.Equal(t, policyDecision{}, value)
	assert.Equal(t, &gent.ExecutionResult{
		Status: gent.ExecutionPaused, TerminationReason: gent.TerminationLimitExceeded,
		TurnId: execCtx.TurnId(), ExceededLimit: &gent.LimitExceeded{
			Limit: &limit, MatchedKey: gent.SCIterations, CurrentValue: 1,
		},
	}, result)
	h.AssertModelCalls(t, "review", 1)
	req := h.ModelRequests("review")[0]
	assert.Equal(t, gent.NewTask(gent.TextPart("Edited")).Messages, req.Messages)
	assert.Equal(t, task, h.Calls()[0].Task)
	assert.Equal(t, "grok-4.7", req.Options.Model)
	require.NotNil(t, req.Options.Temperature)
	require.NotNil(t, req.Options.TopP)
	assert.Equal(t, 0.7, *req.Options.Temperature)
	assert.Equal(t, 0.95, *req.Options.TopP)
	assert.Equal(t, 1, execCtx.Stats().GetCounter(gent.SCOutputRejectedTotal))
}
