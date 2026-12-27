package genttest_test

import (
	"context"
	"errors"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/output"
	"github.com/rickchristie/gent/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Observe the managed call without replacing argument validation or execution. A handler gets
// the logical execution ID. The reply must keep the separate ID from the native request.
type observedChain struct {
	gent.ToolChain
	identity gent.ToolIdentity
	call     gent.PlannedToolCall
	record   *gent.ToolCallRecord
}

func (c *observedChain) ExecuteNext(execCtx *gent.ExecutionContext, plan *gent.ToolPlan,
	format gent.TextFormat,
) (*gent.ToolCallRecord, error) {
	c.call = plan.Calls[plan.NextCall]
	c.identity = gent.ToolIdentity{RunId: execCtx.RunId(), ContextId: execCtx.ContextId(),
		AttemptId: execCtx.AttemptId(), ToolCallId: c.call.Id}
	record, err := c.ToolChain.ExecuteNext(execCtx, plan, format)
	c.record = record
	return record, err
}

func TestCallTool(t *testing.T) {
	type lookup struct {
		ID string `json:"id"`
	}
	type input struct {
		arguments  string
		deprecated bool
	}
	type mocks struct {
		result *gent.ToolExecutionResponse
		err    error
	}
	type expected struct {
		inputs  []lookup
		kind    gent.ToolResponseKind
		status  gent.ToolStatus
		parts   []gent.ContentPart
		details string
	}
	type testCase struct {
		name  string
		in    input
		mocks mocks
		want  expected
	}
	const valid = `{"id":"visits"}`
	const malformed = "args: expected a complete JSON object with values compatible " +
		"with the input schema."
	accepted := []lookup{{ID: "visits"}}
	steering := gent.DefaultSteeringMessages()
	answer := mocks{result: &gent.ToolExecutionResponse{Status: gent.ToolExecuted,
		Parts: []gent.ContentPart{gent.TextPart("Book a visit.")}, Instructions: "Confirm the date."}}
	success := expected{inputs: accepted, kind: gent.ToolResponseExecution, status: gent.ToolExecuted,
		parts: []gent.ContentPart{gent.TextPart("Book a visit."), gent.TextPart("Confirm the date.")}}
	private := []gent.ContentPart{gent.TextPart("Private details")}
	cases := []testCase{
		{"active", input{arguments: valid}, answer, success},
		{"deprecated", input{arguments: valid, deprecated: true}, answer, success},
		{"blocked", input{arguments: valid}, mocks{result: &gent.ToolExecutionResponse{
			Status: gent.ToolBlocked, Parts: private, Instructions: "Choose another area."}},
			expected{inputs: accepted, kind: gent.ToolResponseExecution, status: gent.ToolBlocked,
				parts: []gent.ContentPart{gent.TextPart(steering.ToolBlocked),
					gent.TextPart("Choose another area.")}}},
		{"handled error", input{arguments: valid}, mocks{result: &gent.ToolExecutionResponse{
			Status: gent.ToolExecuted, Parts: private}, err: errors.New("private failure")},
			expected{inputs: accepted, kind: gent.ToolResponseCallError,
				parts: []gent.ContentPart{gent.TextPart(steering.ToolError)}}},
		{"model supplied scope", input{arguments: `{"id":"visits","scope":"all"}`}, answer,
			expected{kind: gent.ToolResponseExecution, status: gent.ToolInvalidArguments,
				details: "args.scope: additional field is not permitted."}},
		{"missing field", input{}, answer,
			expected{kind: gent.ToolResponseExecution, status: gent.ToolInvalidArguments,
				details: "args.id: required field is missing."}},
		{"malformed", input{arguments: "{"}, answer, expected{
			kind: gent.ToolResponseExecution, status: gent.ToolInvalidArguments, details: malformed}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var inputs []lookup
			var identities []gent.ToolIdentity
			catalog := toolchain.NewCatalog()
			config := gent.BasicToolConfig{Id: "lookup", Deprecated: tc.in.deprecated}
			spec := gent.DefineToolSpec[*lookup]("lookup").InputCodec("test.lookup", 1).MustBuild()
			err := toolchain.RegisterTool(catalog, spec, func(
				ctx context.Context, _ gent.LoopData, in *lookup,
				settings gent.BasicToolConfig,
			) (*gent.ToolExecutionResponse, error) {
				assert.Equal(t, config, settings)
				identity, found := gent.ToolIdentityFromContext(ctx)
				assert.True(t, found)
				identities = append(identities, identity)
				inputs = append(inputs, *in)
				return tc.mocks.result, tc.mocks.err
			})
			require.NoError(t, err)
			selection, err := catalog.Encode([]gent.ToolConfig{config})
			require.NoError(t, err)
			chain, err := catalog.Build(selection)
			require.NoError(t, err)
			observed := &observedChain{ToolChain: chain}
			reply := genttest.CallTool(t, observed, genttest.ToolCall{
				Name: "lookup", Arguments: tc.in.arguments,
			})
			assert.Equal(t, tc.want.inputs, inputs)
			if len(tc.want.inputs) == 0 {
				assert.Nil(t, identities)
			} else {
				assert.Equal(t, []gent.ToolIdentity{observed.identity}, identities)
			}
			assert.NotEmpty(t, observed.identity.ToolCallId)
			assert.NotEmpty(t, observed.identity.AttemptId)
			assert.NotEmpty(t, observed.identity.RunId)
			assert.NotEmpty(t, observed.identity.ContextId)
			assert.NotEqual(t, observed.identity.ToolCallId, reply.ToolCallID())
			assert.Equal(t, observed.call.ModelCallID, reply.ToolCallID())
			raw := tc.in.arguments
			if raw == "" {
				raw = "{}"
			}
			assert.Equal(t, raw, observed.record.RawArguments())
			assert.Equal(t, observed.record.Response(), reply)
			assert.Equal(t, "lookup", reply.Name())
			assert.Equal(t, tc.want.kind, reply.Kind())
			status, found := reply.ExecutionStatus()
			assert.Equal(t, tc.want.status != "", found)
			assert.Equal(t, tc.want.status, status)
			parts := tc.want.parts
			if tc.want.details != "" {
				correction := chain.GetToolSchema("lookup").Correction("lookup", tc.want.details)
				parts = []gent.ContentPart{gent.TextPart(steering.InvalidArguments),
					gent.TextPart(correction)}
			}
			assert.Equal(t, parts, reply.Parts())
		})
	}
}

func TestCallToolMatchesSharedModelReply(t *testing.T) {
	pdf := genttest.SamplePDF()
	parts := []gent.ContentPart{gent.TextPart("Report"), gent.PDFPart(pdf)}
	chain := toolchain.NewSearch(toolchain.SearchHintSimpleList).
		RegisterEngine(toolchain.NewRegexToolSearcher())
	chain.RegisterTool(gent.DefineTool("read", func(context.Context, gent.LoopData, struct{}) (
		*gent.ToolExecutionResponse, error,
	) {
		return &gent.ToolExecutionResponse{Status: gent.ToolExecuted, Parts: parts}, nil
	}).MustBuild())
	require.NoError(t, chain.Initialize())
	call := genttest.ToolCall{Name: "execute_tool", Arguments: `{"tool":"read","args":{}}`}
	reply := genttest.CallTool(t, chain, call)

	// Compare with what the next model request receives, including the actual file bytes.
	h := genttest.NewHarness(t, genttest.Script{call, genttest.Answer{Text: "Done"}})
	loop := react.NewLoop(gent.DefaultModelId, output.NewTextOutput())
	runner := executor.NewRunner(loop, &gent.Config{
		Runtime: h.Runtime(), ToolChain: chain, AttachmentStore: genttest.NewAttachmentStore(),
	})
	_, _, err := runner.Run(t.Context(), "read", gent.NewTask(gent.TextPart("Read the report.")))
	require.NoError(t, err)
	requests := h.ModelRequests(gent.DefaultModelId)
	require.Len(t, requests, 2)
	messages := requests[1].Messages
	last := messages[len(messages)-1]
	require.Equal(t, gent.ChatMessageTypeTool, last.Role)
	require.Len(t, last.Parts, 1)
	actual := last.Parts[0].(*gent.ModelToolCallResponse)
	assert.Equal(t, "execute_tool", reply.Name())
	assert.Equal(t, actual.Name(), reply.Name())
	assert.Equal(t, actual.Kind(), reply.Kind())
	status, found := reply.ExecutionStatus()
	assert.True(t, found)
	assert.Equal(t, gent.ToolExecuted, status)
	assert.Equal(t, actual.Parts(), reply.Parts())
	assert.Equal(t, parts, reply.Parts())
}

func TestCallToolReturnsOuterProgramReply(t *testing.T) {
	calls := 0
	chain := toolchain.New()
	chain.RegisterTool(gent.DefineTool("read", func(context.Context, gent.LoopData, struct{}) (
		*gent.ToolExecutionResponse, error,
	) {
		calls++
		return &gent.ToolExecutionResponse{Status: gent.ToolExecuted,
			Parts: []gent.ContentPart{gent.TextPart("inner")}}, nil
	}).MustBuild())
	outer := &observedChain{ToolChain: toolchain.NewJsToolChainWrapper(chain)}
	reply := genttest.CallTool(t, outer, genttest.ToolCall{
		Name: "run_code", Arguments: `{"code":"tool.call({tool:'read',args:{}});"}`,
	})
	assert.Equal(t, 1, calls)
	assert.Equal(t, "run_code", reply.Name())
	assert.Equal(t, outer.record.Response(), reply)
}

func TestCallToolEmptySelection(t *testing.T) {
	chain, err := toolchain.NewCatalog().Build(nil)
	require.NoError(t, err)
	reply := genttest.CallTool(t, chain, genttest.ToolCall{Name: "missing"})
	assert.Equal(t, "missing", reply.Name())
	assert.Equal(t, gent.ToolResponseCallError, reply.Kind())
	want := gent.DefaultSteeringMessages().ToolUnavailable
	assert.Equal(t, []gent.ContentPart{gent.TextPart(want)}, reply.Parts())
}
