package gent

import (
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/rickchristie/gent/internal/jsonfields"
)

// MarshalRunViewDisplay returns display version 1 for the reference run explorer. Use the
// registry that replayed the view. It reads the public view directly and performs no file I/O.
// Each document owns its shared values. A failed application codec marks only its field as
// unavailable. The host controls access to prompts and diagnostics. Use Marshal for recovery.
//
// Keep the public paths, message order and source identities even when the wire format shares
// a body. A Hook can change one occurrence. The explorer must still resolve each independently.
// Bump displayVersion if a path or its meaning changes. HTTP compression reduces transfer size
// but cannot remove duplicate values from the JSON the browser must parse.
func (r *CodecRegistry) MarshalRunViewDisplay(view *RunView) ([]byte, error) {
	if view == nil {
		return nil, errors.New("gent: cannot display a nil RunView")
	}
	d := displayEncoder{
		displayWire: displayWire{ids: make(map[string]int), strings: make(map[string]int),
			names: make(map[string]string)},
		codecs: r, pointers: make(map[any]int), records: make(map[reflect.Type]displayRecord),
	}
	root := d.record(reflect.ValueOf(view).Elem())
	return d.document(root), nil
}

type displayEncoder struct {
	displayWire
	codecs   *CodecRegistry
	records  map[reflect.Type]displayRecord
	path     []string
	pointers map[any]int
	failures int
}

type displayField struct {
	jsonfields.Field
	omitEmpty bool
	omitZero  bool
}

type displayRecord struct {
	fields   []displayField
	useCodec bool
}

func (d *displayEncoder) child(v reflect.Value, name string) int {
	d.path = append(d.path, name)
	id := d.value(v)
	d.path = d.path[:len(d.path)-1]
	return id
}

func (d *displayEncoder) value(v reflect.Value) int {
	if !v.IsValid() {
		return d.literal("null")
	}
	if v.Kind() == reflect.Interface {
		return d.value(v.Elem())
	}
	// A concrete typed nil inside an error interface can have a saved value and a message.
	// Give the application codec the same input it received when the event was saved.
	if binding, ok := d.codecs.lookupType(v.Type()); ok && binding.codec != nil {
		if _, framework := binding.codec.(savedValueEncoder); !framework {
			return d.codecValue(v)
		}
	}
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return d.literal("null")
		}
		// After a codec on the pointer itself, storage uses the target's representation.
		// A pointer-only JSON summary cannot replace a saved application value.
		return d.pointer(v)
	case reflect.Slice, reflect.Map:
		if v.IsNil() {
			return d.literal("null")
		}
	}
	switch data := v.Interface().(type) {
	case DataContent:
		return d.composite('{', []string{"Data"},
			[]int{d.child(reflect.ValueOf(data.value), "Data")})
	case ModelToolCallResponse:
		return d.record(reflect.ValueOf(data.data))
	case ToolCallRecord:
		return d.record(reflect.ValueOf(data.data))
	case CallOptions:
		if data.original != nil {
			return d.record(reflect.ValueOf(savedCallOptionsV1{data, *data.original}))
		}
		return d.record(v)
	case json.RawMessage:
		return d.raw(data, v)
	}

	switch v.Interface().(type) {
	case json.Number, json.Marshaler, encoding.TextMarshaler:
		// RegisterType saves a container's contents even if its ordinary JSON method omits
		// them. Keep that evidence. Scalar methods supply their actual saved representation.
		switch v.Kind() {
		case reflect.Struct, reflect.Map, reflect.Slice, reflect.Array:
			if _, app := d.applicationShape(v.Type()); app {
				return d.codecValue(v)
			}
		}
		raw, err := json.Marshal(v.Interface())
		if err != nil {
			return d.codecValue(v)
		}
		return d.raw(raw, v)
	}
	switch v.Kind() {
	case reflect.Struct:
		return d.record(v)
	case reflect.Map:
		if !displayPropertyKey(v.Type().Key()) {
			return d.codecValue(v)
		}
		keys := v.MapKeys()
		slices.SortFunc(keys, func(a, b reflect.Value) int {
			return strings.Compare(a.String(), b.String())
		})
		names := make([]string, len(keys))
		items := make([]int, len(keys))
		for i, key := range keys {
			names[i] = key.String()
			items[i] = d.child(v.MapIndex(key), names[i])
		}
		return d.composite('{', names, items)
	case reflect.Slice, reflect.Array:
		if v.Kind() == reflect.Slice && v.Type().Elem() == reflect.TypeFor[byte]() {
			break // Use the standard JSON byte encoding.
		}
		items := make([]int, v.Len())
		for i := range items {
			items[i] = d.child(v.Index(i), strconv.Itoa(i))
		}
		return d.composite('[', nil, items)
	case reflect.String:
		return d.text(v.String())
	case reflect.Bool:
		return d.literal(strconv.FormatBool(v.Bool()))
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return d.literal(strconv.FormatInt(v.Int(), 10))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return d.literal(strconv.FormatUint(v.Uint(), 10))
	}
	raw, err := json.Marshal(v.Interface())
	if err != nil {
		return d.codecValue(v)
	}
	return d.literal(string(raw))
}

// Built-in text keys include the framework's metadata names. An application key needs its
// registered type and data. A JSON property name cannot carry that data or distinguish keys
// whose underlying bytes would both encode as the same replacement character.
func displayPropertyKey(t reflect.Type) bool {
	if t.Kind() != reflect.String || t == reflect.TypeFor[json.Number]() {
		return false
	}
	binding, ok := builtinCodecRegistry().byType[t]
	return ok && binding.shape != nil && !binding.shape.scalarMethods
}

func (d *displayEncoder) pointer(v reflect.Value) int {
	key := v.Interface()
	if id, ok := d.pointers[key]; ok {
		return id
	}
	before := d.failures
	id := d.value(v.Elem())
	if before == d.failures {
		// An unavailable value carries its occurrence's path. Only reuse complete nodes.
		d.pointers[key] = id
	}
	return id
}

func (d *displayEncoder) applicationShape(t reflect.Type) (*codecShape, bool) {
	if _, builtin := builtinCodecRegistry().byType[t]; builtin {
		return nil, false
	}
	binding, ok := d.codecs.lookupType(t)
	return binding.shape, ok && binding.shape != nil
}

func (d *displayEncoder) recordFields(t reflect.Type) displayRecord {
	if record, ok := d.records[t]; ok {
		return record
	}
	fields := jsonfields.Fields(t)
	record := displayRecord{fields: make([]displayField, 0, len(fields))}
	shape, app := d.applicationShape(t)
	if app && len(fields) != shape.valueCount {
		// JSON can hide saved fields through a name conflict or an explicit exclusion.
		record.useCodec = true
	}
	for _, field := range fields {
		if app && len(field.Index) != 1 {
			record.useCodec = true
		}
		tag := "," + t.FieldByIndex(field.Index).Tag.Get("json") + ","
		// Application storage keeps these fields. Nil can mean inherit, and empty can mean
		// clear. Only framework records use omission to define their public display layout.
		record.fields = append(record.fields, displayField{Field: field,
			omitEmpty: !app && strings.Contains(tag, ",omitempty,"),
			omitZero:  !app && strings.Contains(tag, ",omitzero,")})
	}
	d.records[t] = record
	return record
}

func (d *displayEncoder) record(v reflect.Value) int {
	record := d.recordFields(v.Type())
	if record.useCodec {
		return d.codecValue(v)
	}
	fields := record.fields
	names := make([]string, 0, len(fields))
	items := make([]int, 0, len(fields))
	for _, field := range fields {
		child, err := v.FieldByIndexErr(field.Index)
		if err != nil {
			continue // A nil embedded pointer has no visible properties.
		}
		if field.omitEmpty && displayEmpty(child) {
			continue
		}
		if field.omitZero && child.IsZero() {
			continue
		}
		id := d.child(child, field.Name)
		if field.Quoted && d.nodes[id].kind == 0 && d.nodes[id].literal != "null" &&
			!displayHasMarshaler(child) {
			id = d.text(d.nodes[id].literal)
		}
		names = append(names, field.Name)
		items = append(items, id)
	}
	return d.composite('{', names, items)
}

func displayHasMarshaler(v reflect.Value) bool {
	switch v.Interface().(type) {
	case json.Marshaler, encoding.TextMarshaler:
		return true
	}
	return false
}

func displayEmpty(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Map, reflect.Slice, reflect.String, reflect.Array:
		return v.Len() == 0
	case reflect.Struct:
		return false
	default:
		return v.IsZero()
	}
}

func (d *displayEncoder) raw(data []byte, source reflect.Value) int {
	// Treat an accepted component or custom codec's JSON as data. Applying the registry again
	// to an object parsed from that JSON could recursively call the same application codec.
	value, err := indexSavedJSON(data)
	if err != nil {
		return d.unavailable(source, err)
	}
	id, err := d.rawNode(value.document.valueAt(0))
	if err != nil {
		return d.unavailable(source, err)
	}
	return id
}

func (d *displayEncoder) rawNode(v savedJSONValue) (int, error) {
	var names []string
	var items []int
	add := func(child savedJSONValue) error {
		id, err := d.rawNode(child)
		if err == nil {
			items = append(items, id)
		}
		return err
	}
	switch v.kind() {
	case '{':
		err := v.object(func(name string, child savedJSONValue) error {
			names = append(names, name)
			return add(child)
		})
		return d.composite('{', names, items), err
	case '[':
		err := v.array(add)
		return d.composite('[', nil, items), err
	case '"':
		var s string
		err := tableString(v, &s)
		return d.text(s), err
	default:
		return d.literal(string(v.bytes())), nil
	}
}

func (d *displayEncoder) codecValue(v reflect.Value) int {
	// The storage byte limit applies to a saved component or document. A readable compressed
	// archive can hold a larger logical value. Inspection needs only this component's encoding.
	encoder := newValueEncoder(d.codecs)
	issues := &inspectionErrors{}
	encoder.inspection = issues
	enc, err := encoder.encode(v, 0)
	if err != nil {
		return d.unavailable(v, err)
	}
	if issue, ok := enc.Data.(inspectionError); ok {
		return d.unavailable(v, issue)
	}
	if issues.count() > 0 {
		d.failures += issues.count()
		enc.Data = issues.data(enc.Data, displayPath(d.path), enc.Type)
	}
	raw, err := json.Marshal(enc.Data)
	if err != nil {
		return d.unavailable(v, fmt.Errorf("display %s: %w", enc.Type, err))
	}
	names := []string{"type", "version", "data"}
	items := []int{d.text(enc.Type), d.literal(strconv.Itoa(enc.Version)),
		d.raw(raw, v)}
	if cause, ok := v.Interface().(error); ok {
		names = append(names, "message")
		items = append(items, d.errorMessage(v, cause))
	}
	return d.composite('{', names, items)
}

// A codec can represent a typed nil pointer even when its Error method requires a receiver.
// Keep the codec data and report a failed message read at its own path.
func (d *displayEncoder) errorMessage(v reflect.Value, cause error) (id int) {
	defer func() {
		if problem := recover(); problem != nil {
			d.path = append(d.path, "message")
			id = d.unavailable(v, fmt.Errorf("read error message: %v", problem))
			d.path = d.path[:len(d.path)-1]
		}
	}()
	return d.text(cause.Error())
}

func (d *displayEncoder) unavailable(v reflect.Value, err error) int {
	d.failures++
	name := v.Type().String()
	if binding, ok := d.codecs.lookupType(v.Type()); ok {
		name = binding.id
	}
	return d.composite('{', []string{"unavailable", "path", "type", "error"},
		[]int{d.literal("true"), d.text(displayPath(d.path)), d.text(name), d.text(err.Error())})
}
