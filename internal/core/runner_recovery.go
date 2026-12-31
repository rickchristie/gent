package gent

import "fmt"

// BindManagedRecovery is internal to Gent. The reference loop supplies its native message and
// frame preparation without adding a public continuation method to the custom Loop interface.
func BindManagedRecovery(
	execCtx *ExecutionContext, prepare func(*ExecutionContext) (bool, error),
) {
	execCtx.prepareRecovery = prepare
}

func (runner *Runner[T]) prepareRecovery(execCtx *ExecutionContext) error {
	// A worker can stop after saving recovery and before entering Next. The saved phase
	// certifies the prepared replies and resume position for this plan. Even an Unresolved
	// report completes the check. A new attempt alone must never repeat that check or write.
	if execCtx.Phase() == PhaseRecoveryCompleted {
		execCtx.setPhase(execCtx.resumePhase)
		return nil
	}
	plan, found, err := execCtx.SavedToolPlan()
	if err != nil {
		return err
	}
	if found && plan.NextCall < len(plan.Calls) {
		// Recovery still belongs to the old task and must use its saved allowance. NewTurn
		// can reset turn limits only after required recovery finishes. With no pending work,
		// it can admit new input even when the previous turn used its entire allowance.
		execCtx.checkLimits()
		if execCtx.iteration <= execCtx.completedIteration {
			execCtx.EnforceIterationLimit()
		}
		if err := execCtx.Context().Err(); err != nil {
			return err
		}
	}
	prepare := execCtx.prepareRecovery
	if prepare == nil {
		prepare = prepareManagedPlan
	}
	resume := execCtx.Phase()
	changed, err := prepare(execCtx)
	if err != nil {
		return fmt.Errorf("gent: recovery preparation for run %q turn %q: %w",
			execCtx.RunId(), execCtx.TurnId(), err)
	}
	if !changed {
		return nil
	}
	execCtx.resumePhase = resume
	if err := execCtx.CommitCheckpoint(PhaseRecoveryCompleted); err != nil {
		return err
	}
	execCtx.setPhase(resume)
	return nil
}

func prepareManagedPlan(execCtx *ExecutionContext) (bool, error) {
	plan, found, err := execCtx.SavedToolPlan()
	if err != nil || !found {
		return false, err
	}
	if plan.AttemptId == execCtx.AttemptId() {
		return false, nil
	}
	chain := execCtx.config.ToolChain
	changed := plan.NextCall < len(plan.Calls)
	if plan.NextCall < len(plan.Calls) && chain == nil {
		return false, fmt.Errorf("gent: saved tool plan needs Config.ToolChain")
	}
	for plan.NextCall < len(plan.Calls) {
		// A previous attempt's plan takes the recovery path, never the business-call path.
		if _, err := chain.ExecuteNext(execCtx, plan); err != nil {
			return false, err
		}
	}
	return changed, nil
}
