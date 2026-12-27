package genttest

import (
	"fmt"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/format"
	core "github.com/rickchristie/gent/internal/core"
	"github.com/rickchristie/gent/output"
	"github.com/rickchristie/gent/toolchain"
)

// CallTool dispatches one native request through chain in a fresh turn without a model.
// Supply only Name and Arguments. Use test clients for the handler's external dependencies.
// A nil chain has no tools. A deprecated tool remains callable by name.
// Invalid arguments, blocked operations and handled tool errors return the read-only reply
// for the model. Setup and execution failures fail the test. Use [NewHarness] for worker
// configuration, multiple calls and recovery. Supply one optional data instance to
// observe handler changes. Admission calls ResetTurn on that instance.
func CallTool(
	t testing.TB, chain gent.ToolChain, call ToolCall, data ...gent.LoopData,
) *gent.ModelToolCallResponse {
	t.Helper()
	if call.Result != nil || call.Err != nil {
		t.Fatalf("genttest: CallTool %q uses the supplied chain. Only Record accepts Result or Err",
			call.Name)
	}
	if chain == nil {
		// An empty catalog selection has the same unavailable-tool reply as ReAct.
		chain = toolchain.New()
	}
	loop := &toolLoop{call: call}
	cfg := &gent.Config{ToolChain: chain, AttachmentStore: NewAttachmentStore()}
	if len(data) > 1 {
		t.Fatal("genttest: CallTool accepts at most one LoopData instance")
	}
	if len(data) == 1 {
		cfg.NewLoopData = func() gent.LoopData { return data[0] }
	}
	runner := executor.NewRunner(loop, cfg)
	_, _, err := runner.Run(t.Context(), t.Name(), gent.NewTask(gent.TextPart("Call the tool.")))
	check(t, err)
	if loop.reply == nil {
		t.Fatalf("genttest: tool %q finished without a reply", call.Name)
	}
	return loop.reply
}

// A managed turn supplies the execution identity and checkpoints before and after dispatch.
// The tool reply belongs to the outer call, even when a program calls other tools internally.
type toolLoop struct {
	call  ToolCall
	reply *gent.ModelToolCallResponse
}

func (*toolLoop) Output() gent.Output[string] { return output.NewTextOutput() }

func (loop *toolLoop) Next(execCtx *gent.ExecutionContext) (*gent.AgentLoopResult, error) {
	chain := execCtx.Config().ToolChain
	request := loop.call.request(execCtx.RunId() + ":" + toolID(0))
	plan, err := chain.PrepareCalls(execCtx, []*gent.ModelToolCallRequest{request})
	if err != nil {
		return nil, fmt.Errorf("prepare tool %q: %w", loop.call.Name, err)
	}
	if len(plan.Calls) != 1 {
		return nil, fmt.Errorf("tool %q planned %d calls, want 1", loop.call.Name, len(plan.Calls))
	}
	if err := execCtx.SetToolPlan(plan); err != nil {
		return nil, err
	}
	if _, err := chain.ExecuteNext(execCtx, plan, format.NewXML()); err != nil {
		return nil, fmt.Errorf("execute tool %q: %w", loop.call.Name, err)
	}
	if len(plan.Results) != 1 {
		return nil, fmt.Errorf("tool %q returned %d replies, want 1", loop.call.Name, len(plan.Results))
	}
	// The test receives the file bytes a model can read. The store lasts for this call only.
	loop.reply, err = core.ProgramToolReply(execCtx, plan.Results[0].Response())
	if err != nil {
		return nil, err
	}
	if loop.reply.ToolCallID() != request.ID || loop.reply.Name() != loop.call.Name {
		return nil, fmt.Errorf("tool %q call %q received a reply for %q call %q",
			loop.call.Name, request.ID, loop.reply.Name(), loop.reply.ToolCallID())
	}
	// The test consumes the tool reply directly. Finish the turn with no assistant text.
	return gent.AcceptOutput(execCtx, &gent.OutputResult[string]{Accepted: true}, nil)
}
