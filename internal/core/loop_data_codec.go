package gent

import (
	"fmt"
	"reflect"
	"unicode/utf8"
)

// A component owns its checkpoint contract. Its inner EncodedValue can use a different
// codec, so only the outer type and version select the factory.
type loopDataKey struct {
	name    string
	version int
}

type loopDataFactory struct {
	typ    reflect.Type
	create func() LoopData
}

func loopDataIdentity(data LoopData) (loopDataKey, error) {
	v := reflect.ValueOf(data)
	switch v.Kind() {
	case reflect.Invalid:
		return loopDataKey{}, fmt.Errorf("gent: missing LoopData")
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		if v.IsNil() {
			return loopDataKey{}, fmt.Errorf("gent: nil LoopData %T", data)
		}
	}
	key := loopDataKey{data.CheckpointType(), data.CheckpointVersion()}
	if key.name == "" || !utf8.ValidString(key.name) || key.version < 1 {
		return loopDataKey{}, fmt.Errorf("gent: invalid LoopData type %q version %d",
			key.name, key.version)
	}
	if key.name == new(BasicLoopData).CheckpointType() &&
		v.Type() != reflect.TypeFor[*BasicLoopData]() {
		return loopDataKey{}, fmt.Errorf("gent: reserved LoopData type %q", key.name)
	}
	return key, nil
}

// RegisterLoopData records only the constructor. The sample is never shared with a run.
func RegisterLoopData(c *CodecRegistry, factory func() LoopData) error {
	if factory == nil {
		return fmt.Errorf("gent: missing LoopData factory")
	}
	sample := factory()
	key, err := loopDataIdentity(sample)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loopData == nil {
		c.loopData = make(map[loopDataKey]loopDataFactory)
	}
	if _, exists := c.loopData[key]; exists {
		return fmt.Errorf("gent: duplicate LoopData type %q version %d", key.name, key.version)
	}
	c.loopData[key] = loopDataFactory{reflect.TypeOf(sample), factory}
	return nil
}

func (c *CodecRegistry) dataFactory(saved SavedCheckpointState) (loopDataFactory, bool) {
	if c == nil {
		return loopDataFactory{}, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	factory, ok := c.loopData[loopDataKey{saved.Type, saved.Version}]
	return factory, ok
}

// Run application code outside the registry lock. Check the actual instance before using
// a factory that may have changed its configuration since registration.
func (f loopDataFactory) newData(saved SavedCheckpointState) (LoopData, error) {
	data := f.create()
	key, err := loopDataIdentity(data)
	if err != nil {
		return nil, err
	}
	if reflect.TypeOf(data) != f.typ || key.name != saved.Type || key.version != saved.Version {
		return nil, fmt.Errorf("gent: LoopData factory expected %s (%q version %d), got %T "+
			"(%q version %d)", f.typ, saved.Type, saved.Version, data, key.name, key.version)
	}
	return data, nil
}

// SetInitialLoopData captures private data for the first turn. Register its factory with
// LoopDataCodec. Send the prepared task with CodecRegistry.Marshal, never ordinary JSON.
// The caller can reuse the data or its save buffer immediately after this method returns.
func (t *Task) SetInitialLoopData(data LoopData) error {
	key, err := loopDataIdentity(data)
	if err != nil {
		return err
	}
	value, err := captureComponent("data", data, EncodedValue{})
	if err != nil {
		return err
	}
	if err := validateEncodedValueText(value); err != nil {
		return err
	}
	t.InitialLoopData = &SavedCheckpointState{Type: key.name, Version: key.version, Value: value}
	return nil
}

func validLoopData(saved *SavedCheckpointState) bool {
	return saved.Type != "" && utf8.ValidString(saved.Type) && saved.Version > 0 &&
		validSavedValue(saved.Value) && utf8.ValidString(saved.Value.Type) &&
		utf8.ValidString(saved.Value.DeclaredType)
}

func (c *CodecRegistry) initialFactory(saved *SavedCheckpointState) (loopDataFactory, error) {
	factory, ok := c.dataFactory(*saved)
	if !ok {
		return loopDataFactory{}, fmt.Errorf("gent: no LoopData factory for %q version %d",
			saved.Type, saved.Version)
	}
	return factory, nil
}

func (c *CodecRegistry) initialData(saved *SavedCheckpointState) (LoopData, error) {
	if !validLoopData(saved) {
		return nil, fmt.Errorf("gent: invalid initial LoopData")
	}
	factory, err := c.initialFactory(saved)
	if err != nil {
		return nil, err
	}
	data, err := factory.newData(*saved)
	if err != nil {
		return nil, err
	}
	// Reset factory defaults before loading the caller's first-turn fields. Subsequent
	// turns reset the accepted instance as usual. Restore never enters this path.
	data.ResetTurn()
	if err := restoreComponent(data, *saved); err != nil {
		return nil, fmt.Errorf("gent: restore initial LoopData %q version %d: %w",
			saved.Type, saved.Version, err)
	}
	return data, nil
}
