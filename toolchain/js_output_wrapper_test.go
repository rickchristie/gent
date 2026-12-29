package toolchain

import (
	"fmt"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCodeOutputWrapper(t *testing.T) {
	type input struct {
		code string
		wrap func(string) string
	}
	type expected struct{ output string }
	type testCase struct {
		name string
		in   input
		want expected
	}
	plain := func(s string) string { return s }
	mark := func(s string) string { return "Result: " + s }
	const logged = `console.log("one"); console.log("two");`
	const output = `one
two`
	const tagged = `<output>
one
two
</output>`
	assert.Equal(t, tagged, DefaultCodeOutputWrapper(output))
	assert.PanicsWithValue(t, "gent: nil code output wrapper", func() {
		NewJsToolChainWrapper(New()).WithCodeOutputWrapper(nil)
	})
	for _, tc := range []testCase{
		{"default", input{logged, nil}, expected{tagged}},
		{"console", input{logged, mark}, expected{"Result: " + output}},
		{"identity", input{logged, plain}, expected{output}},
		{"no console", input{"const n=2;", mark}, expected{"Result: Code executed successfully."}},
		{"syntax", input{"var x = @;", mark}, expected{"Result: " +
			`SyntaxError: SyntaxError: (anonymous): Line 1:9 Unexpected token ILLEGAL (and 2 more errors)
`}},
		{"runtime", input{"undefinedVar;", mark}, expected{
			`Result: ReferenceError: undefinedVar is not defined

1 | undefinedVar;
    ^ ReferenceError: undefinedVar is not defined
`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chain := NewJsToolChainWrapper(New())
			if tc.in.wrap != nil {
				chain.WithCodeOutputWrapper(tc.in.wrap)
			}
			runToolScenario(t, chain, &gent.Config{}, func(execCtx *gent.ExecutionContext) {
				records, err := executeTestCode(chain, execCtx, tc.in.code)
				require.NoError(t, err)
				require.Len(t, records, 1)
				assert.Equal(t, gent.ToolExecuted, records[0].Execution().Status)
				assert.Equal(t, []gent.ContentPart{gent.TextPart(tc.want.output)},
					records[0].Response().Parts())
			})
		})
	}
}

func TestBlankCodeOutputStopsBeforeAcceptance(t *testing.T) {
	type input struct{ rendered string }
	type expected struct{ completed int }
	type testCase struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []testCase{
		{"empty", input{""}, expected{0}},
		{"whitespace", input{"  "}, expected{0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chain := NewJsToolChainWrapper(New()).WithCodeOutputWrapper(func(string) string {
				return tc.in.rendered
			})
			var plan *gent.ToolPlan
			calls := []*gent.ModelToolCallRequest{nativeCall("run_code", `{"code":"console.log(7)"}`)}
			loop := planTestLoop(chain, calls, &plan)
			runner, execCtx, _ := newToolTestRun(t, t.Context(), loop, &gent.Config{ToolChain: chain})
			answer, result, err := runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Calculate.")))
			require.Error(t, err)
			assert.EqualError(t, err, fmt.Sprintf(
				"gent: Loop.Next %T failed in run %q turn %q iteration 1: "+
					"gent: internal tool %q in run %q turn %q context %q call %q: "+
					"gent: run_code output wrapper returned blank text",
				loop, execCtx.RunId(), execCtx.TurnId(), nativeCodeTool, execCtx.RunId(),
				execCtx.TurnId(), execCtx.ContextId(), plan.Calls[0].Id))
			assert.Empty(t, answer)
			assert.Nil(t, result)
			assert.Empty(t, plan.Results)
			view := toolArchive(t, execCtx)
			assert.Nil(t, view.Checkpoint.Outcome)
			completed := 0
			for _, event := range view.Activity {
				if _, ok := event.Payload.(*gent.AfterToolCallEvent); ok {
					completed++
				}
			}
			assert.Equal(t, tc.want, expected{completed})
		})
	}
}
