package gent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
)

// BindCheckpointState binds an explicit extension before execution. Save/Restore methods must
// only copy local state; they must not publish events or call external services.
func (execCtx *ExecutionContext) BindCheckpointState(name string, component CheckpointState) error {
	if name == "" || component == nil || component.CheckpointType() == "" ||
		component.CheckpointVersion() < 1 {
		return fmt.Errorf("%w: invalid checkpoint component %q", ErrUnsupportedRecovery, name)
	}
	execCtx.run.mu.Lock()
	defer execCtx.run.mu.Unlock()
	if execCtx.run.components == nil {
		execCtx.run.components = map[string]CheckpointState{}
	}
	if existing := execCtx.run.components[name]; existing != nil {
		if !reflect.ValueOf(existing).Comparable() || existing != component {
			return fmt.Errorf("gent: component %q already bound", name)
		}
	}
	execCtx.run.components[name] = component
	return nil
}

func (execCtx *ExecutionContext) captureExtensions() (map[string]SavedCheckpointState, error) {
	execCtx.run.mu.RLock()
	var previous map[string]SavedCheckpointState
	if point := execCtx.run.view.Checkpoint; point != nil {
		previous = point.Contexts[0].Extensions
	}
	components := make(map[string]CheckpointState, len(execCtx.run.components))
	for name, component := range execCtx.run.components {
		components[name] = component
	}
	execCtx.run.mu.RUnlock()
	values := make(map[string]SavedCheckpointState, len(components))
	for name, component := range components {
		saved, err := captureComponent(name, component, previous[name].Value)
		if err != nil {
			return nil, err
		}
		values[name] = SavedCheckpointState{component.CheckpointType(),
			component.CheckpointVersion(), saved}
	}
	return values, nil
}

func captureComponent(name string, component CheckpointState, previous EncodedValue) (
	EncodedValue, error,
) {
	value, err := component.SaveCheckpointState()
	if err != nil {
		return EncodedValue{}, fmt.Errorf("gent: save component %q: %w", name, err)
	}
	if value == nil || value.Type == "" || value.Version < 1 || len(value.Data) == 0 {
		return EncodedValue{}, fmt.Errorf("gent: invalid state from component %q", name)
	}
	saved, err := freezeCheckpointValue(*value, previous)
	if err != nil {
		return EncodedValue{}, fmt.Errorf("gent: invalid state from component %q: %w", name, err)
	}
	return saved, nil
}

// A component can retain or edit its input. Keep the original bytes for the next receipt,
// another execution of the queued task, or another reader of the accepted outcome.
func restoreComponent(dst CheckpointState, saved SavedCheckpointState) error {
	saved.Value.Data = bytes.Clone(saved.Value.Data)
	return dst.RestoreCheckpointState(&saved.Value)
}

func freezeCheckpointState(
	current, previous map[string]EncodedValue,
) (map[string]EncodedValue, error) {
	if current == nil {
		return nil, nil
	}
	result := make(map[string]EncodedValue, len(current))
	for name, value := range current {
		saved, err := freezeCheckpointValue(value, previous[name])
		if err != nil {
			return nil, fmt.Errorf("gent: invalid checkpoint state %q: %w", name, err)
		}
		result[name] = saved
	}
	return result, nil
}

// A component may reuse its buffer on the next call. Keep immutable bytes when equal.
// Otherwise freeze and normalize the JSON as in the saved envelope, before another callback.
func freezeCheckpointValue(value, previous EncodedValue) (EncodedValue, error) {
	if len(value.Data) == 0 {
		return EncodedValue{}, fmt.Errorf("gent: missing checkpoint value")
	}
	if bytes.Equal(value.Data, previous.Data) {
		value.Data = previous.Data
		return value, nil
	}
	data, err := json.Marshal(value.Data)
	if err != nil {
		return EncodedValue{}, err
	}
	value.Data = data
	return value, nil
}
