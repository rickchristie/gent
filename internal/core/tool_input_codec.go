package gent

import (
	"errors"
	"fmt"
	"reflect"
)

type codecIdentity struct {
	id      string
	version int
}

type toolInputCodec struct {
	primary *codecIdentity
	aliases []codecIdentity
}

// InputCodec sets the write name and version of the named input type. For *Input, register
// Input. Gent already saves the pointer separately. Without this setting the usual declared
// type registration applies, including any custom codec supplied by the application.
func (b *definitionBuilder[I, R]) InputCodec(id string, version int) *definitionBuilder[I, R] {
	b.tool.input.primary = &codecIdentity{id, version}
	return b
}

// InputCodecAlias also reads this earlier name and version with the current input fields.
// Use it only if the representation and meaning remain compatible. It does not convert data.
func (b *definitionBuilder[I, R]) InputCodecAlias(
	id string, version int,
) *definitionBuilder[I, R] {
	b.tool.input.aliases = append(b.tool.input.aliases, codecIdentity{id, version})
	return b
}

func (input toolInputCodec) check(typ reflect.Type) error {
	if input.primary == nil {
		if len(input.aliases) != 0 {
			return errors.New("InputCodecAlias requires InputCodec")
		}
		return nil
	}
	for typ.Kind() == reflect.Pointer && typ.Name() == "" {
		typ = typ.Elem()
	}
	if typ.PkgPath() == "" || typ.Kind() == reflect.Interface || typ.Kind() == reflect.Pointer {
		return fmt.Errorf("InputCodec requires a named concrete input type, got %s", typ)
	}
	if _, builtin := builtinCodecRegistry().registeredType(typ); builtin {
		return fmt.Errorf("InputCodec cannot replace a built-in codec for %s", typ)
	}
	if err := checkCodecIdentity(input.primary.id, input.primary.version, typ); err != nil {
		return err
	}
	seen := map[string]bool{input.primary.id: true}
	for _, alias := range input.aliases {
		if err := checkCodecIdentity(alias.id, alias.version, typ); err != nil {
			return err
		}
		if seen[alias.id] {
			return fmt.Errorf("duplicate input codec name %q", alias.id)
		}
		seen[alias.id] = true
	}
	return nil
}

// RegisterCodecs registers the input without enabling the tool. A bound tool can repeat the
// same registration when the Runner configures the tool chain for another execution.
func (t *ToolSpec[I]) RegisterCodecs(registry *CodecRegistry) error {
	if t.input.primary == nil {
		return registry.RegisterValueType(reflect.TypeFor[I]())
	}
	if err := registry.registerDeclaredType(reflect.TypeFor[I](), t.input); err != nil {
		return fmt.Errorf("tool %q input: %w", t.name, err)
	}
	return nil
}

// RegisterToolInput keeps the inferred input registration of hand-written tools. A tool may
// have its own unrelated RegisterCodecs method. Only built definitions opt into this binding.
func RegisterToolInput(registry *CodecRegistry, tool any) error {
	if bound, ok := tool.(interface{ registerInput(*CodecRegistry) error }); ok {
		return bound.registerInput(registry)
	}
	input := reflect.ValueOf(tool).MethodByName("Call").Type().In(1)
	return registry.RegisterValueType(input)
}

func (t *definedTool[I]) registerInput(registry *CodecRegistry) error {
	return t.ToolSpec.RegisterCodecs(registry)
}

func (reg *typeRegistration) input(typ reflect.Type, input toolInputCodec) error {
	primary := input.primary
	if old, ok := reg.registeredType(typ); ok {
		if old.id != primary.id || old.version != primary.version || old.codec != nil {
			return fmt.Errorf("gent: type %s already registered as %q version %d",
				typ, old.id, old.version)
		}
	} else if err := reg.declare(typ, primary); err != nil {
		return err
	}
	for _, alias := range input.aliases {
		if old, ok := reg.registeredID(alias.id); ok {
			if old.hasAliases && old.typ == typ && old.version == alias.version {
				continue
			}
			return fmt.Errorf("gent: codec %q already registered for %s version %d",
				alias.id, old.typ, old.version)
		}
		if _, ok := reg.pending[alias.id]; ok {
			return fmt.Errorf("gent: conflicting declared type %s", alias.id)
		}
	}
	return nil
}
