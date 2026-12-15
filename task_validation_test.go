package gent_test

import (
	"fmt"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
)

func TestValidateTaskMatchesNewTurn(t *testing.T) {
	type input struct{ task *gent.Task }
	type expected struct{ err string }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	user := gent.TextParts(gent.ChatMessageTypeHuman, "Continue.")
	system := gent.TextParts(gent.ChatMessageTypeSystem, "Use the report.")
	request := &gent.ModelMessage{Role: gent.ChatMessageTypeAI, Parts: []gent.ContentPart{
		gent.ModelToolCallRequest{ID: "read", FunctionCall: &gent.FunctionCall{Name: "lookup"}},
	}}
	record, err := gent.NewToolCallRecordBuilder("lookup-1", "attempt-1", "lookup").
		Execution(&gent.ToolExecutionResponse{Status: gent.ToolExecuted,
			Parts: []gent.ContentPart{gent.TextPart("Found.")}}).
		ModelReply("read", "lookup", gent.TextPart("Found.")).Build()
	if !assert.NoError(t, err) {
		return
	}
	reply := &gent.ModelMessage{Role: gent.ChatMessageTypeTool,
		Parts: []gent.ContentPart{record.Response()}}
	assistant := &gent.ModelMessage{Role: gent.ChatMessageTypeAI, Parts: []gent.ContentPart{
		&gent.AssistantContent{MessageId: "prior", Content: []gent.ContentPart{
			(*gent.CachedContent)(nil),
		}},
	}}
	cases := []testCase{
		{"nil task", input{nil}, expected{"Task is nil"}},
		{"missing user", input{&gent.Task{}},
			expected{"Task.Messages must contain at least one user message"}},
		{"invalid instructions", input{&gent.Task{Instructions: []*gent.ModelMessage{user}}},
			expected{"Instructions[0] must be a system message"}},
		{"nil message", input{&gent.Task{Messages: []*gent.ModelMessage{user, nil}}},
			expected{"Messages[1] is nil"}},
		{"misplaced instructions", input{&gent.Task{Messages: []*gent.ModelMessage{system, user}}},
			expected{`Messages[0] has invalid conversation role "system"`}},
		{"nil part", input{gent.NewTask(nil)}, expected{"Messages[0]: content part is nil"}},
		{"nil assistant part", input{&gent.Task{Messages: []*gent.ModelMessage{assistant, user}}},
			expected{`Messages[0]: gent: assistant item "prior": content part is nil`}},
		{"missing reply", input{&gent.Task{Messages: []*gent.ModelMessage{user, request}}},
			expected{"Task.Messages has unanswered tool calls: read"}},
		{"complete tool exchange", input{&gent.Task{Messages: []*gent.ModelMessage{
			user, request, reply,
		}}}, expected{}},
		{"instructions", input{&gent.Task{Instructions: []*gent.ModelMessage{system},
			Messages: []*gent.ModelMessage{user}}}, expected{}},
		{"file", input{gent.NewTask(gent.TextPart("Read."), gent.PDFPart([]byte("report")))},
			expected{}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			task := test.input.task
			err := gent.ValidateTask(task)
			if test.expected.err == "" {
				assert.NoError(t, err)
			} else {
				assert.EqualError(t, err, test.expected.err)
			}

			h := genttest.NewHarness(t, genttest.Script{genttest.Answer{Text: "OK"}})
			loop := react.NewLoop(gent.DefaultModelId, output.NewTextOutput())
			runner := executor.NewRunner(loop, &gent.Config{
				Runtime: h.Runtime(), AttachmentStore: genttest.NewAttachmentStore(),
			})
			execCtx, err := runner.NewExecutionContext(t.Context(), "validation")
			if !assert.NoError(t, err) {
				return
			}
			defer execCtx.Release()
			answer, result, err := runner.NewTurn(execCtx, task)
			if test.expected.err != "" {
				assert.EqualError(t, err, fmt.Sprintf("gent: validate NewTurn input for run %q: %s",
					execCtx.RunId(), test.expected.err))
				assert.Equal(t, "", answer)
				assert.Nil(t, result)
				assert.Equal(t, "", execCtx.TurnId())
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, "OK", answer)
			assert.Equal(t, &gent.ExecutionResult{Status: gent.ExecutionFinished,
				TurnId: execCtx.TurnId(), TerminationReason: gent.TerminationSuccess,
				Output: []gent.ContentPart{gent.TextPart("OK")}}, result)
		})
	}
}
