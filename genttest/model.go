package genttest

import (
	"context"
	"fmt"

	"github.com/rickchristie/gent"
)

type localModel struct {
	h     *Harness
	index int
	call  gent.ModelCall
	usage gent.GenerationInfo
	step  Step
}

// Model returns the local response at a zero-based model step for use with an application's
// own loop. Repeating a logical operation returns the same response on a replacement worker.
func (h *Harness) Model(index int) gent.Model {
	return h.model(index)
}

func (h *Harness) model(index int) *localModel {
	m := &localModel{h: h, index: index, step: h.script[index]}
	switch step := m.step.(type) {
	case Answer:
		m.call, m.usage = step.Call, step.Usage
	case Refusal:
		m.call, m.usage = step.Call, step.Usage
	case ToolCall:
	default:
		panic(scriptError(index, step))
	}
	return m
}

func (m *localModel) ModelName() string {
	if m.call.Model != "" {
		return m.call.Model
	}
	return "scripted"
}

func (m *localModel) Provider() string {
	if m.call.Provider != "" {
		return m.call.Provider
	}
	return "genttest"
}

func (m *localModel) PrepareRequest(execCtx *gent.ExecutionContext, req *gent.ModelCallRequest,
	chain gent.ToolChain,
) (*gent.ModelCallRequest, error) {
	if err := m.h.visit(execCtx.Context(), BeforeModelCall(1), execCtx.RunId()); err != nil {
		return nil, err
	}
	return gent.PrepareModelRequest(execCtx, req, chain)
}

func toolID(index int) string { return fmt.Sprintf("genttest-tool-%d", index) }

func (m *localModel) GenerateContentStream(ctx context.Context, _ *gent.ModelCallRequest) (
	gent.Stream, error,
) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	choice := &gent.ContentChoice{}
	switch step := m.step.(type) {
	case Answer:
		choice.Completion.Status = gent.ModelStatusAnswer
		choice.Parts = []gent.ContentPart{&gent.AssistantContent{
			Type: gent.AssistantContentFinalAnswerCandidate, MessageId: "answer",
			Content: []gent.ContentPart{gent.TextPart(step.Text)},
		}}
		choice.CandidateSource = &gent.ContentSource{MessageIds: []string{"answer"}}
	case Refusal:
		choice.Completion = gent.ModelCompletion{Status: gent.ModelStatusRefused,
			Refusal: &gent.ModelRefusal{Code: step.Code, Content: []gent.ContentPart{
				gent.TextPart(step.Text),
			}}}
	case ToolCall:
		args := step.Arguments
		if args == "" {
			args = "{}"
		}
		choice.Completion.Status = gent.ModelStatusToolCalls
		choice.Parts = []gent.ContentPart{&gent.ModelToolCallRequest{
			ID: toolID(m.index), Type: "function",
			FunctionCall: &gent.FunctionCall{Name: step.Name, Arguments: args},
		}}
	}
	usage := m.usage
	return gent.NewCompletedStream(&gent.ModelCallResponse{
		Choices: []*gent.ContentChoice{choice}, Info: &usage,
	}, nil), nil
}
