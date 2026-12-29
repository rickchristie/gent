package react

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/rickchristie/gent"
	agentutil "github.com/rickchristie/gent/agents"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/rickchristie/gent/output"
	"github.com/rickchristie/gent/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResponseGuardNativeBoundaries(t *testing.T) {
	type input struct {
		text string
		args []string
		max  int
	}
	type expected struct {
		calls    []string
		loops    int
		reminder string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	// A shared list of IDs fills one default block. Checking the concatenation of three
	// independent requests would trigger the default exact threshold before any tool ran.
	var ids []int
	for id := 100; id < 195; id++ {
		ids = append(ids, id)
	}
	body, err := json.Marshal(map[string]any{"ids": ids, "q": "room"})
	require.NoError(t, err)
	block := string(body)
	require.Equal(t, agentutil.DefaultRepetitionConfig().BlockSize, len(block))
	names := []string{"price", "stock", "shipping"}
	looping := `{"q":"` + strings.Repeat("abcdefghij", 160) + `"}`
	cases := []testCase{
		{"three tools share one input", input{"", []string{block, block, block}, 1200},
			expected{calls: names}},
		{"text and arguments share content", input{block, []string{block, block}, 1200},
			expected{calls: names[:2]}},
		{"combined byte limit", input{block, []string{block, block}, 1199},
			expected{reminder: agentutil.DefaultResponseTooLongMessage}},
		{"repetition inside one call", input{"", []string{block, looping}, 0},
			expected{loops: 1, reminder: agentutil.DefaultRecoverMessage}},
		{"near the byte limit", input{"", []string{block, block}, 799},
			expected{reminder: agentutil.DefaultResponseTooLongMessage}},
	}
	for _, tc := range cases {
		for _, delivery := range []string{"stream", "final only"} {
			t.Run(tc.name+"/"+delivery, func(t *testing.T) {
				choice := &gent.ContentChoice{}
				if tc.input.text != "" {
					choice = answerChoice(tc.input.text)
				}
				choice.Completion.Status = gent.ModelStatusToolCalls
				for i, args := range tc.input.args {
					choice.Parts = append(choice.Parts, nativeTestCall(names[i]+"-id", names[i], args))
				}
				model := newMockModel(nativeTestResponse(choice), nativeTestResponse(answerChoice("Done.")))
				var provider gent.Model = model
				if delivery == "final only" {
					provider = &nativeFinalModel{model}
				}
				chain := toolchain.New()
				var calls []string
				for _, name := range names {
					chain.RegisterTool(gent.DefineTool(name, func(
						context.Context, gent.LoopData, map[string]any,
					) (*gent.ToolExecutionResponse, error) {
						calls = append(calls, name)
						return capturedToolResponse("found", nil)
					}).ParameterSchema(nil).MustBuild())
				}
				loop := NewLoop(gent.DefaultModelId, output.NewTextOutput()).
					WithMaxResponseChars(tc.input.max)
				runner, execCtx := newTestExecution(t, loop, &gent.Config{
					Runtime: tt.Runtime(provider), ToolChain: chain,
				})
				task := gent.NewTask(gent.TextPart("Check the rooms."))
				value, result, err := runner.NewTurn(execCtx, task)
				require.NoError(t, err)
				assert.Equal(t, "Done.", value)
				assert.Equal(t, &gent.ExecutionResult{Status: gent.ExecutionFinished,
					TurnId: execCtx.TurnId(), TerminationReason: gent.TerminationSuccess,
					Output: []gent.ContentPart{gent.TextPart("Done.")}}, result)
				require.Len(t, model.capturedMessages, 2)
				assert.Equal(t, tc.expected.calls, calls)
				assert.Equal(t, tc.expected.loops, execCtx.Stats().GetCounter(gent.SCRepetitionLoopTotal))
				if tc.expected.reminder != "" {
					assert.Equal(t, []*gent.ModelMessage{task.Messages[0],
						gent.TextParts(gent.ChatMessageTypeHuman, DefaultReminderWrapper(tc.expected.reminder)),
					}, model.capturedMessages[1])
				}
			})
		}
	}
}
