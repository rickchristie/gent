package genttest

import (
	"context"
	"fmt"

	"github.com/rickchristie/gent"
)

type localModel struct {
	dispatch *dispatch
	index    int
	call     gent.ModelCall
	usage    gent.GenerationInfo
	step     Step
}

func newResponse(index int, step Step) *localModel {
	m := &localModel{index: index, step: step}
	switch step := m.step.(type) {
	case Answer:
		m.call, m.usage = step.Call, step.Usage
	case Refusal:
		m.call, m.usage = step.Call, step.Usage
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
	return gent.PrepareModelRequest(execCtx, req, chain)
}

func toolID(index int) string { return fmt.Sprintf("genttest-tool-%d", index) }

func (call ToolCall) request(id string) *gent.ModelToolCallRequest {
	args := call.Arguments
	if args == "" {
		args = "{}"
	}
	return &gent.ModelToolCallRequest{
		ID: id, Type: "function",
		FunctionCall: &gent.FunctionCall{Name: call.Name, Arguments: args},
	}
}

func (m *localModel) GenerateContentStream(ctx context.Context, req *gent.ModelCallRequest) (
	gent.Stream, error,
) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m.dispatch != nil {
		if err := m.dispatch.record(m.index, req); err != nil {
			return nil, err
		}
	}
	choice := &gent.ContentChoice{}
	switch step := m.step.(type) {
	case ModelError:
		if step.Err == nil {
			return nil, fmt.Errorf("genttest: ModelError at step %d requires an error", m.index)
		}
		return nil, step.Err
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
		choice.Completion.Status = gent.ModelStatusToolCalls
		id := toolID(m.index)
		if m.dispatch != nil {
			id = fmt.Sprintf("%s:%s", m.dispatch.call, id)
		}
		choice.Parts = []gent.ContentPart{step.request(id)}
	}
	usage := m.usage
	return gent.NewCompletedStream(&gent.ModelCallResponse{
		Choices: []*gent.ContentChoice{choice}, Info: &usage,
	}, nil), nil
}
