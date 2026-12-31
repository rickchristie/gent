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
	if task.InitialLoopData != nil {
		if _, err := c.initialFactory(task.InitialLoopData); err != nil {
			return nil, err
		}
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
	if task.InitialLoopData != nil && !validLoopData(task.InitialLoopData) {
		return errors.New("gent: invalid initial LoopData")
	}
	if err := validateInstructions(task.Instructions); err != nil {
		return err
	}
	keys := map[string]bool{}
	userInput := false
	for i, message := range task.Messages {
		if message == nil {
			return fmt.Errorf("Messages[%d] is nil", i)
		}
		if key := message.ContextKey; key != "" {
			if keys[key] {
				return fmt.Errorf("Messages[%d]: duplicate context key %q", i, key)
			}
			if err := checkApplicationMessage(message); err != nil {
				return fmt.Errorf("Messages[%d] key %q: %w", i, key, err)
			}
			keys[key] = true
			continue
		}
		switch message.Role {
		case ChatMessageTypeHuman:
			userInput = true
		case ChatMessageTypeAI:
		default:
			return fmt.Errorf("Messages[%d] has invalid conversation role %q", i, message.Role)
		}
		if err := validateTaskMessage(message); err != nil {
			return fmt.Errorf("Messages[%d]: %w", i, err)
		}
	}
	if !userInput {
		return errors.New("Task.Messages must contain at least one user message")
	}
	return validateTaskFiles(task)
}

func validateInstructions(instructions []*ModelMessage) error {
	for i, message := range instructions {
		if message == nil || message.Role != ChatMessageTypeSystem {
			return fmt.Errorf("Instructions[%d] must be a system message", i)
		}
		if message.ContextKey != "" {
			return fmt.Errorf("Instructions[%d] cannot have a context key", i)
		}
		if err := validateTaskMessage(message); err != nil {
			return fmt.Errorf("Instructions[%d]: %w", i, err)
		}
	}
	return nil
}

func (execCtx *ExecutionContext) admitTurn(
	task *Task, prefix []*ModelMessage, initial LoopData,
) error {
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
	if initial == nil {
		execCtx.data.ResetTurn()
	}
	execCtx.stats.resetTurn()
	// Readers must observe the effective prefix and the task together. Take
	// the run lock first, as checkpoint capture does.
	execCtx.run.mu.Lock()
	execCtx.mu.Lock()
	if initial != nil {
		execCtx.data = initial
		execCtx.run.components["data"] = initial
	}
	execCtx.turnId, execCtx.turnOpen = "turn:"+randomIdentity(), true
	execCtx.savedTask = encoded
	execCtx.instructions = prefix
	execCtx.taskInstructions = task.Instructions
	execCtx.endTime = time.Time{}
	execCtx.result, execCtx.acceptedValue, execCtx.refusal, execCtx.finalResult = nil, nil, nil, nil
	execCtx.finalContentSource = nil
	execCtx.terminationReason, execCtx.phase, execCtx.resumePhase = "", PhaseInitial, ""
	execCtx.mu.Unlock()
	// Clear only task continuation. Counter baselines and other run state must survive because
	// NewTurn keeps cumulative usage. A namespace prefix does not establish state lifetime.
	for _, name := range []string{"gent:react_frame", "gent:tool_plan",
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
	execCtx.publishBeforeExecution(task)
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
