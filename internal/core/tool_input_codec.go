package gent

import (
	"fmt"
	"reflect"
)

type codecIdentity struct {
	id      string
	version int
}

// InputCodec sets the write name and version of the named input type. For *Input, register
// Input. Gent already saves the pointer separately. Without this setting the usual declared
// type registration applies, including any custom codec supplied by the application.
func (b *definitionBuilder[I, R]) InputCodec(id string, version int) *definitionBuilder[I, R] {
	b.tool.input = &codecIdentity{id, version}
	return b
}

func (input *codecIdentity) check(typ reflect.Type) error {
	if input == nil {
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
	return checkCodecIdentity(input.id, input.version, typ)
}

// RegisterCodecs registers the input without enabling the tool. A bound tool can repeat the
// same registration when the Runner configures the tool chain for another execution.
func (t *ToolSpec[I]) RegisterCodecs(registry *CodecRegistry) error {
	if t.input == nil {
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
