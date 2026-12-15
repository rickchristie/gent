package gent

import core "github.com/rickchristie/gent/internal/core"

// DefaultModelId is the conventional role for a single model. Bind it explicitly.
// A missing role never selects another adapter.
const DefaultModelId = core.DefaultModelId

// ModelRegistry maps logical roles such as "planner" to provider adapters. A role is
// independent of a ModelCall.Id and the provider and model names used for accounting.
type ModelRegistry = core.ModelRegistry

// Runtime shares model bindings between runners. Only execution state and accepted evidence
// are saved. Restore can use new bindings without calling a model for an accepted operation.
type Runtime = core.Runtime

// NewRuntime copies the registry. Each shared adapter must support concurrent use.
// A loop that never calls a model can omit Config.Runtime or use an empty registry.
func NewRuntime(models ModelRegistry) *Runtime { return core.NewRuntime(models) }
