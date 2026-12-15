package gent

import (
	"fmt"
	"maps"
)

// DefaultModelId is the conventional binding for an agent with one model.
const DefaultModelId = "default"

// ModelRegistry maps application roles to provider adapters.
type ModelRegistry map[string]Model

// Runtime shares immutable bindings across conversations. It owns no execution or replay state.
type Runtime struct {
	models   ModelRegistry
	observer *RuntimeObserver
}

func NewRuntime(models ModelRegistry) *Runtime {
	return &Runtime{models: maps.Clone(models)}
}

// ModelProgress is the position of an observed adapter after one dispatch. Only a completed
// operation can advance the saved position. An interrupted dispatch can then be repeated.
type ModelProgress struct {
	Name     string
	Previous EncodedValue
	Value    EncodedValue
}

// RuntimeObserver is internal to Gent. It observes the application's actual worker and replaces
// only model dispatch. An observed runtime has no provider registry to fall back to.
type RuntimeObserver struct {
	Model    func(*ExecutionContext, string, string, *ModelProgress) (Model, error)
	NewTurn  func(*ExecutionContext, *Task) (func([]*ModelMessage), error)
	Restore  func(*RunState) func(*ExecutionContext)
	Continue func(*ExecutionContext)
	Recorder func(Recorder) Recorder
	Tool     func(*ToolCallRecord)
}

func NewObservedRuntime(observer RuntimeObserver) *Runtime {
	return &Runtime{observer: &observer}
}

func (r *Runtime) resolve(execCtx *ExecutionContext, id, callId string) (
	Model, *ModelProgress, error,
) {
	if r != nil && id != "" {
		if r.observer != nil {
			progress := &ModelProgress{}
			model, err := r.observer.Model(execCtx, id, callId, progress)
			return model, progress, err
		}
		if model := r.models[id]; model != nil {
			return model, nil, nil
		}
	}
	return nil, nil, fmt.Errorf("gent: model %q is not registered for call %q in run %q turn %q",
		id, callId, execCtx.RunId(), execCtx.TurnId())
}

func (config *Config) observer() *RuntimeObserver {
	if config.Runtime == nil {
		return nil
	}
	return config.Runtime.observer
}
