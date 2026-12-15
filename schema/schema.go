// Package schema provides JSON Schema building and validation utilities.
//
// # Quick Start
//
//	tool, err := gent.DefineTool("search", searchFunc).
//	    Description("Search for information").
//	    Parameters(
//	        schema.Field("query").Description("Search query").MinLength(1),
//	        schema.Field("limit").Description("Max results").Min(1).Max(100).Optional(),
//	    ).Build()
//
// ToolChain automatically validates inputs against the schema before execution.
// See [Object], [Property], and individual builder functions for detailed documentation.
package schema

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// Schema represents a JSON Schema definition.
// It provides both the raw map representation (for serialization/prompts)
// and a compiled validator (for runtime validation).
type Schema struct {
	raw         map[string]any
	compiled    *jsonschema.Schema
	externalURL string
}

// CheckSelfContained reports a dependency that a worker cannot resolve from the document.
func (s *Schema) CheckSelfContained() error {
	if s.externalURL != "" {
		return fmt.Errorf("schema needs external resource %q", s.externalURL)
	}
	return nil
}

// Raw returns a read-only JSON representation. Use Copy before editing a schema independently.
// Managed model requests make their own mutable view before request hooks run.
func (s *Schema) Raw() map[string]any {
	if s == nil {
		return nil
	}
	return s.raw
}

// Validate validates the given data against the schema.
// Returns nil if valid, or an error describing the validation failure.
func (s *Schema) Validate(data any) error {
	if s == nil || s.compiled == nil {
		return nil
	}
	if object, ok := data.(map[string]any); ok && object == nil {
		data = nil
	}
	if array, ok := data.([]any); ok && array == nil {
		data = nil
	}
	if data == nil && s.raw["type"] == "object" {
		return &ValidationError{
			Err: fmt.Errorf(
				"args is null or missing, expected object"+
					" with required properties: %s",
				s.requiredList(),
			),
		}
	}
	err := s.compiled.Validate(data)
	if err != nil {
		return &ValidationError{Err: err}
	}
	return nil
}

// requiredList returns a comma-separated list of required properties
// from the raw schema, or "(none)" if there are none.
func (s *Schema) requiredList() string {
	if s.raw == nil {
		return "(none)"
	}
	req, ok := s.raw["required"]
	if !ok {
		return "(none)"
	}
	switch v := req.(type) {
	case []string:
		return strings.Join(v, ", ")
	case []any:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			if str, ok := item.(string); ok {
				parts = append(parts, str)
			}
		}
		return strings.Join(parts, ", ")
	default:
		return "(none)"
	}
}

// DescribeFields returns a formatted list of all properties from the schema,
// including their types, descriptions, and whether they are required.
// Properties are sorted alphabetically for deterministic output.
// Returns "" if the schema is nil or has no properties.
func (s *Schema) DescribeFields() string {
	if s == nil || s.raw == nil {
		return ""
	}
	propsRaw, ok := s.raw["properties"]
	if !ok {
		return ""
	}
	props, ok := propsRaw.(map[string]any)
	if !ok || len(props) == 0 {
		return ""
	}

	requiredSet := make(map[string]bool)
	if req, ok := s.raw["required"]; ok {
		switch v := req.(type) {
		case []string:
			for _, r := range v {
				requiredSet[r] = true
			}
		case []any:
			for _, item := range v {
				if str, ok := item.(string); ok {
					requiredSet[str] = true
				}
			}
		}
	}

	names := make([]string, 0, len(props))
	for name := range props {
		names = append(names, name)
	}
	sort.Strings(names)

	var sb strings.Builder
	for _, name := range names {
		propRaw := props[name]
		propMap, ok := propRaw.(map[string]any)
		if !ok {
			continue
		}

		typStr := describeType(propMap)
		desc, _ := propMap["description"].(string)

		sb.WriteString("  - 'args.")
		sb.WriteString(name)
		sb.WriteString("' (")
		if requiredSet[name] {
			sb.WriteString("required, ")
		}
		sb.WriteString(typStr)
		sb.WriteString(")")
		if desc != "" {
			sb.WriteString(": ")
			sb.WriteString(desc)
		}
		sb.WriteString("\n")
	}
	return sb.String()
}

// describeType returns a human-readable type string for a property map.
func describeType(propMap map[string]any) string {
	typ, _ := propMap["type"].(string)
	if typ == "array" {
		if items, ok := propMap["items"].(map[string]any); ok {
			if itemType, ok := items["type"].(string); ok {
				return "array of " + itemType
			}
		}
		return "array"
	}
	if typ == "" {
		return "any"
	}
	return typ
}

// ExampleObject builds a representative example object from the
// schema. Each field gets a zero-value placeholder for its type:
// string → "...", integer → 0, number → 0, boolean → false,
// arrays of objects → single-element array with nested example.
// Returns nil if the schema is nil or has no properties.
func (s *Schema) ExampleObject() map[string]any {
	if s == nil || s.raw == nil {
		return nil
	}
	return exampleFromRaw(s.raw)
}

// exampleFromRaw recursively builds an example object from a
// raw schema map.
func exampleFromRaw(raw map[string]any) map[string]any {
	propsRaw, ok := raw["properties"]
	if !ok {
		return nil
	}
	props, ok := propsRaw.(map[string]any)
	if !ok || len(props) == 0 {
		return nil
	}

	result := make(map[string]any, len(props))
	for name, propRaw := range props {
		propMap, ok := propRaw.(map[string]any)
		if !ok {
			continue
		}
		result[name] = exampleValue(propMap)
	}
	return result
}

// exampleValue returns a placeholder value for a property schema.
func exampleValue(propMap map[string]any) any {
	typ, _ := propMap["type"].(string)
	switch typ {
	case "string":
		return "..."
	case "integer":
		return 0
	case "number":
		return 0
	case "boolean":
		return false
	case "array":
		items, ok := propMap["items"].(map[string]any)
		if !ok {
			return []any{}
		}
		itemType, _ := items["type"].(string)
		if itemType == "object" {
			nested := exampleFromRaw(items)
			if nested != nil {
				return []any{nested}
			}
		}
		return []any{exampleValue(items)}
	case "object":
		nested := exampleFromRaw(propMap)
		if nested != nil {
			return nested
		}
		// Map type: additionalProperties defines value schema
		if addProps, ok :=
			propMap["additionalProperties"].(map[string]any); ok {
			return map[string]any{
				"<key>": exampleValue(addProps),
			}
		}
		return map[string]any{}
	default:
		return nil
	}
}

// FormatForLLM returns safe correction details and the complete expected schema. It never
// includes a raw validator error, rejected value, or custom format implementation error.
func (s *Schema) FormatForLLM(toolName string, data map[string]any) string {
	if s == nil {
		return ""
	}
	err := s.Validate(data)
	if err == nil {
		return ""
	}
	return s.Correction(toolName, SafeValidationDetails(err))
}

// Correction combines safe authored details with the full schema. Callers can use it for parse
// and typed-conversion failures too, so direct, shared, and PTC calls use the same message core.
func (s *Schema) Correction(toolName, details string) string {
	raw := map[string]any{"type": "object"}
	if s != nil {
		raw = s.raw
	}
	data, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		panic(fmt.Errorf("compiled schema is not JSON: %w", err))
	}
	return fmt.Sprintf("Invalid arguments for tool %q.\n%s\nExpected input schema:\n%s",
		toolName, details, data)
}

// cleanErrorMsg strips noisy prefixes from jsonschema error messages
// and appends property context from the instance location if present.
func cleanErrorMsg(msg, instanceLoc string) string {
	// Skip top-level "doesn't validate with" or
	// "jsonschema validation failed" messages.
	if strings.Contains(msg, "doesn't validate with") {
		return ""
	}
	if strings.HasPrefix(
		msg, "jsonschema validation failed",
	) {
		return ""
	}

	// If the instance location points to a specific property,
	// append context like "for 'args.propname'".
	path := instanceLocToArgsPath(instanceLoc)
	if path != "" {
		msg = msg + " for '" + path + "'"
	}

	return msg
}

// instanceLocToArgsPath converts a jsonschema instance location
// to an args.-prefixed dot path. Numeric segments (array indices)
// are rendered as [] to show the structural path rather than a
// specific index.
// Examples: "" → "", "/" → "", "/count" → "args.count",
// "/items/0" → "args.items[]", "/items/0/qty" → "args.items[].qty"
func instanceLocToArgsPath(loc string) string {
	if loc == "" || loc == "/" {
		return ""
	}
	parts := strings.Split(
		strings.TrimPrefix(loc, "/"), "/",
	)
	var sb strings.Builder
	sb.WriteString("args")
	for _, p := range parts {
		if isDigit(p) {
			sb.WriteString("[]")
		} else {
			sb.WriteString(".")
			sb.WriteString(p)
		}
	}
	return sb.String()
}

// isDigit returns true if s is a non-empty string of ASCII digits.
func isDigit(s string) bool {
	if len(s) == 0 {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// ValidationError wraps a JSON Schema validation error with a cleaner message.
type ValidationError struct {
	Err error
}

func (e *ValidationError) Error() string {
	if failure, ok := e.Err.(*jsonschema.ValidationError); ok {
		return "schema validation failed: " + exactBounds(failure).Error()
	}
	return fmt.Sprintf("schema validation failed: %v", e.Err)
}

func (e *ValidationError) Unwrap() error {
	return e.Err
}

// Compile compiles a raw schema map into a Schema with a compiled validator.
// Returns an error if the schema is invalid.
func Compile(raw map[string]any) (*Schema, error) {
	if raw == nil {
		return nil, nil
	}

	schemaJSON, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal schema: %w", err)
	}
	return compileDocument(schemaJSON, &documentLoader{allowFiles: true})
}

// CompileJSON compiles one self-contained JSON Schema object. A saved document must have the
// same meaning on each worker, so references cannot load files from the worker's filesystem.
func CompileJSON(document json.RawMessage) (*Schema, error) {
	if !utf8.Valid(document) {
		return nil, fmt.Errorf("schema must be valid UTF-8")
	}
	return compileDocument(document, &documentLoader{})
}

// Track actual loads for map-based schemas. An absolute reference can point to an embedded
// definition, so inspecting reference strings would reject some self-contained schemas.
type documentLoader struct {
	allowFiles  bool
	externalURL string
}

func (loader *documentLoader) Load(url string) (any, error) {
	if !loader.allowFiles {
		return nil, fmt.Errorf("external resources are disabled for saved schemas")
	}
	loader.externalURL = url
	return jsonschema.FileLoader{}.Load(url)
}

func compileDocument(document []byte, loader *documentLoader) (*Schema, error) {
	// The compiler's decoder keeps numeric constraints and enum values as json.Number.
	data, err := jsonschema.UnmarshalJSON(bytes.NewReader(document))
	if err != nil {
		return nil, fmt.Errorf("failed to parse schema: %w", err)
	}
	raw, ok := data.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("schema must be a JSON object")
	}

	c := jsonschema.NewCompiler()
	c.UseLoader(loader)
	c.AssertFormat()
	if err := c.AddResource("schema.json", raw); err != nil {
		return nil, fmt.Errorf("failed to add schema resource: %w", err)
	}

	compiled, err := c.Compile("schema.json")
	if err != nil {
		return nil, fmt.Errorf("failed to compile schema: %w", err)
	}

	return &Schema{raw: raw, compiled: compiled, externalURL: loader.externalURL}, nil
}

// MustCompile is like Compile but panics on error.
// Use this for schemas defined at init time.
func MustCompile(raw map[string]any) *Schema {
	s, err := Compile(raw)
	if err != nil {
		panic(err)
	}
	return s
}

// -----------------------------------------------------------------------------
// Schema Builders
// -----------------------------------------------------------------------------

// Object creates an object schema with the given properties.
// Pass property names as variadic arguments to mark them as required.
//
// Example:
//
//	// All properties optional
//	schema.Object(map[string]*schema.Property{
//	    "name": schema.String("User name"),
//	    "age":  schema.Integer("User age"),
//	})
//
//	// "name" and "email" are required
//	schema.Object(map[string]*schema.Property{
//	    "name":  schema.String("User name"),
//	    "email": schema.String("Email address"),
//	    "phone": schema.String("Phone number"),
//	}, "name", "email")
func Object(properties map[string]*Property, required ...string) map[string]any {
	props := make(map[string]any, len(properties))
	for name, prop := range properties {
		props[name] = prop.build()
	}

	schema := map[string]any{
		"type":       "object",
		"properties": props,
	}

	if len(required) > 0 {
		schema["required"] = required
	}

	return schema
}

// Property represents a property in an object schema.
type Property struct {
	nullable    bool
	typ         string
	description string
	enum        []any
	format      string
	minimum     *float64
	maximum     *float64
	minLength   *int
	maxLength   *int
	pattern     string
	items       map[string]any
	properties  map[string]any
	required    []string
	def         any // default value
}

// Schema returns a root value schema from the same builder used for object properties.
func (p *Property) Schema() map[string]any { return p.build() }

// Nullable permits JSON null. It does not make an object field optional.
func (p *Property) Nullable() *Property {
	p.nullable = true
	return p
}

// Nullable permits null alongside a complete schema, including an object or array root.
// Compile takes ownership; the builder remains a setup value owned by the caller.
func Nullable(raw map[string]any) map[string]any { return nullable(raw) }

func (p *Property) build() map[string]any {
	m := map[string]any{}

	if p.typ != "" {
		m["type"] = p.typ
	}
	if p.description != "" {
		m["description"] = p.description
	}
	if len(p.enum) > 0 {
		m["enum"] = p.enum
	}
	if p.format != "" {
		m["format"] = p.format
	}
	if p.minimum != nil {
		m["minimum"] = *p.minimum
	}
	if p.maximum != nil {
		m["maximum"] = *p.maximum
	}
	if p.minLength != nil {
		m["minLength"] = *p.minLength
	}
	if p.maxLength != nil {
		m["maxLength"] = *p.maxLength
	}
	if p.pattern != "" {
		m["pattern"] = p.pattern
	}
	if p.items != nil {
		m["items"] = p.items
	}
	if p.properties != nil {
		m["properties"] = p.properties
	}
	if len(p.required) > 0 {
		m["required"] = p.required
	}
	if p.def != nil {
		m["default"] = p.def
	}
	if p.nullable {
		return nullable(m)
	}

	return m
}

// String creates a string property.
//
// Example:
//
//	schema.String("User's full name")
//	schema.String("Email").Format("email")
//	schema.String("Username").MinLength(3).MaxLength(20)
//	schema.String("Status").Enum("active", "inactive")
func String(description string) *Property {
	return &Property{typ: "string", description: description}
}

// Integer creates an integer property.
//
// Example:
//
//	schema.Integer("User's age")
//	schema.Integer("Count").Min(0).Max(100)
//	schema.Integer("Priority").Enum(1, 2, 3).Default(2)
func Integer(description string) *Property {
	return &Property{typ: "integer", description: description}
}

// Number creates a number property (floating point).
//
// Example:
//
//	schema.Number("Price in dollars")
//	schema.Number("Temperature").Min(-273.15)
//	schema.Number("Percentage").Min(0).Max(100)
func Number(description string) *Property {
	return &Property{typ: "number", description: description}
}

// Boolean creates a boolean property.
//
// Example:
//
//	schema.Boolean("Whether to include metadata")
//	schema.Boolean("Enable notifications").Default(true)
func Boolean(description string) *Property {
	return &Property{typ: "boolean", description: description}
}

// Array creates an array property with the given item schema.
//
// Example:
//
//	// Array of strings
//	schema.Array("List of tags", map[string]any{"type": "string"})
//
//	// Array of integers
//	schema.Array("List of IDs", map[string]any{"type": "integer"})
//
//	// Array of objects
//	schema.Array("List of users", schema.Object(map[string]*schema.Property{
//	    "name": schema.String("User name"),
//	    "id":   schema.Integer("User ID"),
//	}))
func Array(description string, items map[string]any) *Property {
	return &Property{typ: "array", description: description, items: items}
}

// Enum sets allowed values for the property.
//
// Example:
//
//	schema.String("Status").Enum("pending", "active", "closed")
//	schema.Integer("Priority").Enum(1, 2, 3)
func (p *Property) Enum(values ...any) *Property {
	p.enum = values
	return p
}

// Format sets the format for string validation.
//
// Common formats: "email", "date-time", "date", "time", "uri", "uuid", "ipv4", "ipv6"
//
// Example:
//
//	schema.String("Email").Format("email")
//	schema.String("Website").Format("uri")
//	schema.String("Timestamp").Format("date-time")
func (p *Property) Format(format string) *Property {
	p.format = format
	return p
}

// Min sets the minimum value for number/integer properties.
//
// Example:
//
//	schema.Integer("Age").Min(0)
//	schema.Number("Price").Min(0.01)
func (p *Property) Min(min float64) *Property {
	p.minimum = &min
	return p
}

// Max sets the maximum value for number/integer properties.
//
// Example:
//
//	schema.Integer("Percentage").Max(100)
//	schema.Integer("Count").Min(1).Max(1000)
func (p *Property) Max(max float64) *Property {
	p.maximum = &max
	return p
}

// MinLength sets the minimum length for string properties.
//
// Example:
//
//	schema.String("Password").MinLength(8)
//	schema.String("Username").MinLength(3).MaxLength(20)
func (p *Property) MinLength(min int) *Property {
	p.minLength = &min
	return p
}

// MaxLength sets the maximum length for string properties.
//
// Example:
//
//	schema.String("Title").MaxLength(100)
//	schema.String("Bio").MaxLength(500)
func (p *Property) MaxLength(max int) *Property {
	p.maxLength = &max
	return p
}

// Pattern sets a regex pattern for string validation.
//
// Example:
//
//	schema.String("Phone").Pattern(`^\+?[0-9]{10,14}$`)
//	schema.String("Booking ID").Pattern(`^[A-Z]{2}[0-9]{4}$`)
func (p *Property) Pattern(pattern string) *Property {
	p.pattern = pattern
	return p
}

// Default sets the default value for the property.
//
// Example:
//
//	schema.Integer("Limit").Default(10)
//	schema.String("Sort").Enum("asc", "desc").Default("asc")
//	schema.Boolean("Verbose").Default(false)
func (p *Property) Default(value any) *Property {
	p.def = value
	return p
}
