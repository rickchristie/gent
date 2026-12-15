package gent

import (
	"fmt"
	"math"
	"reflect"
)

// Gent requires a 64-bit int to represent every signed v4 count and file size.
const _ int = math.MaxInt64

// Limit initial scratch storage before child validation. A very large slice of zero-size values
// can fail at its first child; its length must not request a large temporary encoding buffer.
// Supported larger values grow their storage only as the traversal reaches their children.
const codecInitialCapacity = 1024

// A registration owns an immutable description of its Go fields and scalar methods. Reusing this
// description avoids reflection allocations for every streamed value. It contains no application
// data, codec results, or limit decisions; those remain specific to each operation.
type codecShape struct {
	fields         []codecField
	storedIntegers map[string]reflect.Type
	valueCount     int
	scalarMethods  bool
}

type codecField struct {
	name     string
	typ      reflect.Type
	wireInt  bool
	private  bool
	callback bool
	optional bool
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
		callback := field.Type.Kind() == reflect.Func && field.Tag.Get("json") == "-"
		// Only Gent can add optional storage fields. Application field tags keep their meaning.
		optional := typ == reflect.TypeFor[ProviderContinuation]() && field.Tag.Get("gent") == "optional"
		runtime := typ == reflect.TypeFor[SaveBatch]() && field.Tag.Get("gent") == "runtime"
		wireType := storedFieldType(typ, field)
		wireInt := wireType != field.Type
		if wireInt {
			if shape.storedIntegers == nil {
				shape.storedIntegers = make(map[string]reflect.Type)
			}
			shape.storedIntegers[field.Name] = wireType
		}
		shape.fields[i] = codecField{name: field.Name, typ: wireType, wireInt: wireInt,
			private: field.PkgPath != "", callback: callback, optional: optional, runtime: runtime}
		if !callback {
			shape.valueCount++
		}
	}
	return shape
}

// Run receipts cover field declarations as well as values. Specify their integer types on the
// saved Gent records so the public Go fields can use int without changing accepted receipts.
func storedFieldType(owner reflect.Type, field reflect.StructField) reflect.Type {
	if owner.PkgPath() != reflect.TypeFor[RunView]().PkgPath() {
		return field.Type
	}
	if field.Tag.Get("gent") == "map[string]int64" && field.Type == reflect.TypeFor[map[string]int]() {
		return reflect.TypeFor[map[string]int64]()
	}
	if field.Type != reflect.TypeFor[int]() {
		return field.Type
	}
	switch field.Tag.Get("gent") {
	case "uint64":
		return reflect.TypeFor[uint64]()
	case "int64":
		return reflect.TypeFor[int64]()
	}
	return field.Type
}

func (r *valueDecoder) readStoredInt(target, value reflect.Value, wireType reflect.Type) error {
	if !value.IsValid() || value.Type() != wireType {
		return fmt.Errorf("gent: expected a stored %s", wireType)
	}
	if wireType.Kind() == reflect.Map {
		if err := r.checkMapAllocation(target.Type(), value.Len()); err != nil {
			return err
		}
		target.Set(reflect.ValueOf(convertCounters[int](value.Interface().(map[string]int64))))
		return nil
	}
	if wireType.Kind() == reflect.Uint64 {
		n := value.Uint()
		if n > math.MaxInt {
			return fmt.Errorf("gent: %d exceeds the maximum int %d", n, math.MaxInt)
		}
		target.SetInt(int64(n))
		return nil
	}
	target.SetInt(value.Int())
	return nil
}

// Convert a decoded v4 counter map or supply its released type to an application codec.
// Nil and empty maps have distinct saved representations.
func convertCounters[To, From int | int64](counters map[string]From) map[string]To {
	if counters == nil {
		return nil
	}
	result := make(map[string]To, len(counters))
	for key, count := range counters {
		result[key] = To(count)
	}
	return result
}

// Declarations can contain application registrations. Keep these names within one encode call,
// so a later operation sees any newly registered types without a shared cache invalidation rule.
func (encoder *valueEncoder) declaredFieldType(typ reflect.Type) string {
	if name, ok := encoder.declarations[typ]; ok {
		return name
	}
	name := encoder.fieldTypeName(typ, rawJSONWireName, encoder.aliases)
	if encoder.declarations == nil {
		encoder.declarations = make(map[reflect.Type]string)
	}
	encoder.declarations[typ] = name
	return name
}
