package gent

import (
	"fmt"
	"math"
	"reflect"
)

// Gent uses 64-bit int for counts, positions and file sizes.
const _ int = math.MaxInt64

// Limit initial scratch storage before child validation. A very large slice of zero-size values
// can fail at its first child; its length must not request a large temporary encoding buffer.
// Supported larger values grow their storage only as the traversal reaches their children.
const codecInitialCapacity = 1024

// Keep the original receipts when the optional extension is absent. An older reader must
// reject a keyed message instead of treating its application text as user input.
// A queue consumer that only knows v1 must reject a seeded task instead of dropping its data.
const extendedValueVersion = 2

// A registration owns an immutable description of its Go fields and scalar methods. Reusing this
// description avoids reflection allocations for every streamed value. It contains no application
// data, codec results, or limit decisions; those remain specific to each operation.
type codecShape struct {
	positions     []int
	fields        []codecField
	valueCount    int
	scalarMethods bool
	extension     string
}

type codecField struct {
	name     string
	typ      reflect.Type
	private  bool
	callback bool
	runtime  bool
}

func newCodecShape(typ reflect.Type) *codecShape {
	shape := &codecShape{scalarMethods: scalarHasJSONMethods(typ)}
	if typ.Kind() != reflect.Struct {
		return shape
	}
	shape.fields = make([]codecField, typ.NumField())
	for i := range typ.NumField() {
		field := typ.Field(i)
		if (typ == reflect.TypeFor[Task]() || typ == reflect.TypeFor[SavedOutcome]()) &&
			field.Tag.Get("gent") == "loopData" ||
			typ == reflect.TypeFor[ModelMessage]() && field.Name == "ContextKey" ||
			typ == reflect.TypeFor[toolCallRecordData]() && field.Name == "ProgramCalls" {
			shape.extension = field.Name
		}
		callback := field.Type.Kind() == reflect.Func && field.Tag.Get("json") == "-"
		runtime := typ == reflect.TypeFor[SaveBatch]() && field.Tag.Get("gent") == "runtime"
		if typ.PkgPath() == reflect.TypeFor[RunView]().PkgPath() &&
			field.Tag.Get("gent") == "position" {
			shape.positions = append(shape.positions, i)
		}
		shape.fields[i] = codecField{name: field.Name, typ: field.Type,
			private: field.PkgPath != "", callback: callback, runtime: runtime}
		if !callback {
			shape.valueCount++
		}
	}
	return shape
}

// Positions use int in Go and on disk. A negative position has no meaning in a run.
// Apply the same check to new values, independent copies and values read from storage.
func (s *codecShape) checkPositions(v reflect.Value) error {
	for _, i := range s.positions {
		if n := v.Field(i).Int(); n < 0 {
			return fmt.Errorf("%s.%s: gent: negative position %d", v.Type(), s.fields[i].name, n)
		}
	}
	return nil
}

// Declarations can contain application registrations. Keep these names within one encode call,
// so a later operation sees any newly registered types without a shared cache invalidation rule.
func (encoder *valueEncoder) declaredFieldType(typ reflect.Type) string {
	if name, ok := encoder.declarations[typ]; ok {
		return name
	}
	name := encoder.CodecRegistry.declaredFieldType(typ)
	if encoder.declarations == nil {
		encoder.declarations = make(map[reflect.Type]string)
	}
	encoder.declarations[typ] = name
	return name
}
