package genttest

import (
	"fmt"
	"slices"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents"
	"github.com/rickchristie/gent/agents/react"
	core "github.com/rickchristie/gent/internal/core"
)

type scriptLoop struct {
	*react.Agent[string]
	steps Script
	pad   func(*gent.ExecutionContext, Step) error
}

const positionKey = "genttest:script-position"

// The saved turn ID distinguishes a later NewTurn from Continue. Keeping one entry bounds
// the state, and using built-in types lets a fresh reader replay it without a kit codec.
func scriptIndex(execCtx *gent.ExecutionContext) (int, error) {
	value, found, err := execCtx.CheckpointState(positionKey)
	if err != nil || !found {
		return 0, err
	}
	positions, ok := value.(map[string]int)
	if !ok {
		return 0, fmt.Errorf("genttest: invalid saved script position %T", value)
	}
	return positions[execCtx.TurnId()], nil
}

func (l *scriptLoop) Next(execCtx *gent.ExecutionContext) (*gent.AgentLoopResult, error) {
	i, err := scriptIndex(execCtx)
	if err != nil {
		return nil, err
	}
	if i < 0 || i >= len(l.steps) {
		return nil, errScriptEnd
	}
	step := l.steps[i]
	if l.pad != nil {
		if err := l.pad(execCtx, step); err != nil {
			return nil, err
		}
	}
	next := &gent.AgentLoopResult{Action: gent.LAContinue}
	switch step := step.(type) {
	case Answer, Refusal, ModelError:
		next, err = l.respond(execCtx, i)
	case ToolCall:
		next, err = react.NewLoop(fixtureId(i), l.Output()).Next(execCtx)
	case CommonEvent:
		execCtx.PublishCommonEvent(step.Name, step.Description, step.Data)
		err = execCtx.RecordingError()
	case HistoryMessage:
		entry := &gent.HistoryEntry{Messages: []*gent.MessageContent{{
			Role: step.Role, Parts: step.Parts,
		}}}
		for key, value := range step.Metadata {
			entry.SetMetadata(gent.RecordMetadataKey(key), value)
		}
		err = execCtx.AppendRecord(entry, true)
	case Failure:
		if step.Err == nil {
			return nil, fmt.Errorf("genttest: Failure at step %d requires an error", i)
		}
		return nil, step.Err
	case Stop:
		// Save the next step before Stop asks the Runner to capture the pause.
	default:
		return nil, fmt.Errorf("genttest: unsupported step %T", step)
	}
	if err != nil {
		return nil, err
	}
	if next.Action == gent.LATerminate {
		return next, nil
	}
	// A rejected output advances with its saved steering. A failed operation leaves the
	// previous position intact so a replacement worker retries the same step.
	position := map[string]int{execCtx.TurnId(): i + 1}
	if err = execCtx.SetCheckpointState(positionKey, position); err != nil {
		return nil, err
	}
	if _, stop := step.(Stop); stop {
		execCtx.Stop()
	}
	return next, nil
}

func (l *scriptLoop) respond(execCtx *gent.ExecutionContext, index int) (
	*gent.AgentLoopResult, error,
) {
	records, err := execCtx.Scratchpad()
	if err != nil {
		return nil, err
	}
	history, _ := agents.ScratchpadToMessages(records, execCtx.Iteration())
	messages := append(slices.Clone(execCtx.Instructions()), history...)
	req := gent.NewModelCallRequest(messages)
	if err := l.Output().Configure(req); err != nil {
		return nil, err
	}
	model := newResponse(index, l.steps[index])
	stream, err := execCtx.GenerateModelStream(
		fixtureId(index), model.call, req, execCtx.Config().ToolChain,
	)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	response, err := stream.Response()
	if err != nil {
		return nil, err
	}
	choice := response.Choices[0]
	if err := choice.ValidateCompletion(); err != nil {
		return nil, err
	}
	if refusal := choice.Completion.Refusal; refusal != nil {
		if err := execCtx.AppendRecord(core.AnswerEntry(choice, response.Info, nil), true); err != nil {
			return nil, err
		}
		return &gent.AgentLoopResult{Action: gent.LATerminate,
			TerminationReason: gent.TerminationRefused, Refusal: refusal}, nil
	}
	return core.ProcessCandidate(execCtx, l.Output(), response)
}
