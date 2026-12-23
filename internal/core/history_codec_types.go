package gent

import (
	"fmt"
	"reflect"
)

// RegisterValueType registers a declared tool input/output type and its nested value types.
// It never registers an arbitrary value found while encoding: interface contents still need
// explicit application registration. Existing custom codecs take precedence.
func (r *CodecRegistry) RegisterValueType(typ reflect.Type) error {
	// Tool chains repeat this check before preparing calls. Keep existing bindings on the
	// read path, including a custom codec for the pointer itself.
	for typ != nil {
		if _, ok := r.lookupType(typ); ok {
			return nil
		}
		if typ.Kind() != reflect.Pointer || typ.Name() != "" {
			return r.registerDeclaredType(typ, nil)
		}
		typ = typ.Elem()
	}
	return nil
}

// Collect dependencies before publishing any binding. A conflict in a nested field
// must leave the registry available for a corrected definition.
type typeRegistration struct {
	*CodecRegistry
	seen    map[reflect.Type]bool
	pending map[string]registeredValue
}

func (r *CodecRegistry) registerDeclaredType(typ reflect.Type, input *codecIdentity) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	reg := typeRegistration{CodecRegistry: r}
	if input != nil {
		for typ.Kind() == reflect.Pointer {
			if old, ok := r.registeredType(typ); ok {
				return fmt.Errorf("gent: type %s already registered as %q", typ, old.id)
			}
			typ = typ.Elem()
		}
		if old, ok := r.registeredType(typ); ok {
			if old.id == input.id && old.version == input.version && old.codec == nil {
				return nil
			}
			return fmt.Errorf("gent: type %s already registered as %q version %d",
				typ, old.id, old.version)
		}
	} else if _, ok := r.registeredType(typ); ok {
		return nil
	}
	if err := reg.declare(typ, input); err != nil {
		return err
	}
	for _, value := range reg.pending {
		r.add(value)
	}
	return nil
}

func (reg *typeRegistration) collect(typ reflect.Type) error {
	if reg.seen[typ] {
		return nil
	}
	if _, ok := reg.registeredType(typ); ok {
		return nil
	}
	return reg.declare(typ, nil)
}

func (reg *typeRegistration) declare(typ reflect.Type, identity *codecIdentity) error {
	if reg.seen == nil {
		reg.seen = make(map[reflect.Type]bool)
	}
	reg.seen[typ] = true
	switch typ.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array:
		if err := reg.collect(typ.Elem()); err != nil {
			return err
		}
		if typ.Name() == "" {
			return nil
		}
	case reflect.Map:
		if err := reg.collect(typ.Key()); err != nil {
			return err
		}
		if err := reg.collect(typ.Elem()); err != nil {
			return err
		}
		if typ.Name() == "" {
			return nil
		}
	case reflect.Interface:
		return nil
	case reflect.Func, reflect.Chan, reflect.UnsafePointer, reflect.Complex64, reflect.Complex128:
		return fmt.Errorf("gent: unsupported declared value type %s", typ)
	}
	id := valueTypeId(typ)
	if typ.Name() == "" {
		id = "go/" + typ.String()
	}
	if typ.Kind() == reflect.Struct {
		for i := 0; i < typ.NumField(); i++ {
			field := typ.Field(i)
			if field.PkgPath != "" {
				return fmt.Errorf("gent: unexported field %s.%s requires a codec", typ, field.Name)
			}
			if err := reg.collect(field.Type); err != nil {
				return err
			}
		}
	}
	version := 1
	if identity != nil {
		id, version = identity.id, identity.version
	}
	return reg.addPending(registeredValue{id: id, version: version, typ: typ})
}

func (reg *typeRegistration) addPending(value registeredValue) error {
	if _, ok := reg.registeredID(value.id); ok {
		return fmt.Errorf("gent: conflicting declared type %s", value.id)
	}
	if _, ok := reg.pending[value.id]; ok {
		return fmt.Errorf("gent: conflicting declared type %s", value.id)
	}
	if reg.pending == nil {
		reg.pending = make(map[string]registeredValue)
	}
	reg.pending[value.id] = value
	return nil
}
