package gent

import (
	"context"
	"errors"
	"fmt"
	"time"
)

func (execCtx *ExecutionContext) prepareTask(task *Task) (*Task, error) {
	return execCtx.Codecs().prepareTask(task, execCtx.attachments(false))
}

// PrepareTask validates and freezes an independently owned task before queuing it. Store
// each inline file once. Existing references require no file I/O here. The Runner checks
// new references at admission. Retain the prepared task to reuse its IDs on a retry.
func (c *CodecRegistry) PrepareTask(ctx context.Context, task *Task, store AttachmentStore) (
	*Task, error,
) {
	return c.prepareTask(task, &attachmentPass{ctx: ctx, store: store})
}

func (c *CodecRegistry) prepareTask(task *Task, files *attachmentPass) (*Task, error) {
	if err := files.ctx.Err(); err != nil {
		return nil, err
	}
	if err := ValidateTask(task); err != nil {
		return nil, err
	}
	// Input freezing is required: callers can keep their task after NewTurn returns. The saved
	// instructions and history must not change when those caller-owned values change later.
	saved, err := files.task(task)
	if err != nil {
		return nil, err
	}
	return cloneOwned(c, saved)
}

// ValidateTask keeps the same structural checks for queued input, turn admission and restore.
func ValidateTask(task *Task) error {
	if task == nil {
		return errors.New("Task is nil")
	}
	for i, message := range task.Instructions {
		if message == nil || message.Role != ChatMessageTypeSystem {
			return fmt.Errorf("Instructions[%d] must be a system message", i)
		}
		if err := ValidateContentParts(message.Parts); err != nil {
			return fmt.Errorf("Instructions[%d]: %w", i, err)
		}
	}
	userInput := false
	for i, message := range task.Messages {
		if message == nil {
			return fmt.Errorf("Messages[%d] is nil", i)
		}
		switch message.Role {
		case ChatMessageTypeHuman:
			userInput = true
		case ChatMessageTypeAI, ChatMessageTypeTool:
		default:
			return fmt.Errorf("Messages[%d] has invalid conversation role %q", i, message.Role)
		}
	}
	if !userInput {
		return errors.New("Task.Messages must contain at least one user message")
	}
	if err := validateTaskConversation(task.Messages); err != nil {
		return err
	}
	return validateTaskFiles(task)
}

func (execCtx *ExecutionContext) admitTurn(task *Task, prefix turnPrefix) error {
	if execCtx.turnOpen {
		execCtx.SetTermination(TerminationCanceled, nil, nil)
		execCtx.PublishAfterExecution(TerminationCanceled, nil)
		execCtx.lastOutcome = &SavedOutcome{Result: execCtx.result, CompletedAt: execCtx.endTime}
		// The canceled old turn and the new turn share one acceptance boundary. Keep the old
		// event's TurnId before changing identity, and hold live completion until Save succeeds.
		execCtx.run.mu.Lock()
		if event := execCtx.terminalEvent; event != nil {
			execCtx.terminalEvent = nil
			if err := execCtx.run.queueEvent(event); err != nil {
				execCtx.run.mu.Unlock()
				return execCtx.stopRecording(err)
			}
		}
		execCtx.run.mu.Unlock()
	}
	encoded, err := execCtx.Codecs().Encode(task)
	if err != nil {
		return err
	}
	execCtx.data.ResetTurn()
	execCtx.stats.resetTurn()
	// Readers must observe the effective prefix and its ownership marker together. Take
	// the run lock first, as checkpoint capture does.
	execCtx.run.mu.Lock()
	execCtx.mu.Lock()
	execCtx.turnId, execCtx.turnOpen = "turn:"+randomIdentity(), true
	execCtx.savedTask = encoded
	execCtx.instructions = prefix.Messages
	execCtx.endTime = time.Time{}
	execCtx.result, execCtx.acceptedValue, execCtx.refusal, execCtx.finalResult = nil, nil, nil, nil
	execCtx.finalContentSource = nil
	execCtx.terminationReason, execCtx.phase, execCtx.resumePhase = "", PhaseInitial, ""
	execCtx.mu.Unlock()
	if prefix.outputMarker != nil {
		execCtx.state[outputInstructionsState] = *prefix.outputMarker
	} else {
		delete(execCtx.state, outputInstructionsState)
	}
	// Clear only task continuation. Counter baselines and other run state must survive because
	// NewTurn keeps cumulative usage. A namespace prefix does not establish state lifetime.
	for _, name := range []string{"gent:react_frame", "gent:tool_plan", "gent:search_seen",
		"gent:program", "gent:program_calls", requiredHistoryState} {
		delete(execCtx.state, name)
	}
	execCtx.currentToolPlan, execCtx.boundToolPlans = nil, nil
	execCtx.run.mu.Unlock()
	execCtx.modelReplay = modelReplay{}
	execCtx.run.files.setTask(task)
	if err := execCtx.appendTaskRecords(task.Messages); err != nil {
		return err
	}
	execCtx.PublishBeforeExecution()
	return execCtx.CommitCheckpoint(PhaseInitial)
}

// Instructions returns the accepted system prefix, including any automatic output guidance.
// The slice and its messages are read-only. Reading it opens no attachments. Compaction and
// Continue preserve this prefix. Task returns the original submission.
func (execCtx *ExecutionContext) Instructions() []*ModelMessage {
	execCtx.mu.RLock()
	defer execCtx.mu.RUnlock()
	return execCtx.instructions
}
