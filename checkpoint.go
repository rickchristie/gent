package gent

import (
	"context"
	core "github.com/rickchristie/gent/internal/core"
)

// ExecutionPhase identifies the work that an accepted checkpoint permits next. A savepoint
// protects a transition, so adjacent transitions can share a save if no work depends on the
// intermediate state. A managed external effect always needs its identity, effective input
// and plan accepted first. This applies to each inner tool call in a script.
//
// A model call alone does not require an extra storage round trip. Its evidence and usage
// can remain pending until the next savepoint. Interruption can repeat unsaved model work.
type ExecutionPhase = core.ExecutionPhase

// PhaseInitial means task admission and the turn reset are accepted before loop work.
const PhaseInitial ExecutionPhase = core.PhaseInitial

// PhaseIterationReady means the next Loop.Next entry has an accepted iteration position.
const PhaseIterationReady ExecutionPhase = core.PhaseIterationReady

// PhaseDecisionReady keeps a prepared reference-loop decision for managed continuation.
const PhaseDecisionReady ExecutionPhase = core.PhaseDecisionReady

// PhaseToolReady means the effective input and identity are saved before a managed tool call.
const PhaseToolReady ExecutionPhase = core.PhaseToolReady

// PhaseToolCompleted means a managed tool result and its plan position are accepted.
const PhaseToolCompleted ExecutionPhase = core.PhaseToolCompleted

// PhaseIterationCompleted means the completed iteration state is accepted before the next one.
const PhaseIterationCompleted ExecutionPhase = core.PhaseIterationCompleted

// PhaseCompactionCompleted means the new summary, selection, and trigger state are accepted.
const PhaseCompactionCompleted ExecutionPhase = core.PhaseCompactionCompleted

// PhaseTerminal means the completed-turn outcome and output are accepted.
const PhaseTerminal ExecutionPhase = core.PhaseTerminal

// PhasePaused preserves an unfinished turn at an intentional Stop or limit boundary.
const PhasePaused ExecutionPhase = core.PhasePaused

// PhaseRecoveryCompleted accepts managed recovery preparation before entering the Loop.
const PhaseRecoveryCompleted ExecutionPhase = core.PhaseRecoveryCompleted

// Checkpoint pairs the control position with the history revision and the last event of the
// same transition. Advancing only the cursor could skip work that a new worker still needs.
type Checkpoint = core.Checkpoint

type ContextCheckpoint = core.ContextCheckpoint

type SavedCheckpointState = core.SavedCheckpointState

// SavedOutcome keeps the typed value with the result from one accepted completion or pause.
// Only a Finished outcome replaces RunState's last completed result.
// PrepareSave includes the current root LoopData only in the standalone document.
type SavedOutcome = core.SavedOutcome

// CheckpointState supplies complete local state at each approved savepoint. Stable JSON lets
// Gent reuse an unchanged component in later batches. Restore receives the complete value.
// Capture still runs each time. Reuse requires the same name, component contract and bytes
// in the last accepted checkpoint. A failed save or a removed component cannot supply a value.
type CheckpointState = core.CheckpointState

var ErrIncompatibleCheckpoint = core.ErrIncompatibleCheckpoint

var ErrUnsupportedRecovery = core.ErrUnsupportedRecovery

// ToolIdentity lets a tool pass the stable logical ID to an external idempotency mechanism.
// AttemptId changes after takeover; ToolCallId does not.
type ToolIdentity = core.ToolIdentity

func ToolIdentityFromContext(ctx context.Context) (ToolIdentity, bool) {
	return core.ToolIdentityFromContext(ctx)
}
