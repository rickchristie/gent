package toolchain

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	"github.com/rickchristie/gent"
)

// ToolConfig is a trusted caller's selection for one run. Use concrete JSON fields that
// preserve their values on decode, including the deprecation flag. Keep clients and other
// process resources in the binding function. Only the tool input goes to the model.
type ToolConfig interface {
	// ToolId identifies the registered ToolSpec by name.
	ToolId() string
	// IsDeprecated hides the tool from the model's list. Calls by name are still allowed.
	IsDeprecated() bool
}

// SavedTool is the application-owned JSON record for one selection. Store the ordered list
// alongside the run. Changing the selection does not change the run's saved tool evidence.
type SavedTool struct {
	Id     string
	Config json.RawMessage
}

// Catalog associates checked tool definitions with application settings. Register tools at
// startup. After registration, readers and workers can share the catalog across goroutines.
type Catalog struct {
	tools map[string]catalogTool
	specs []gent.CodecProvider
}

// NewCatalog creates an empty catalog. Use RegisterTool for each definition.
func NewCatalog() *Catalog {
	return &Catalog{tools: make(map[string]catalogTool)}
}

// RegisterTool associates a specification with one concrete configuration type. The validator
// checks both the caller's selection and the worker's saved settings. The binding function gets
// a fresh configuration for each Build. Both callbacks must support concurrent use.
func RegisterTool[I any, C ToolConfig](
	catalog *Catalog, spec *gent.ToolSpec[I], validate func(C) error,
	bind func(C) gent.ToolHandler[I],
) error {
	if spec == nil || spec.Name() == "" {
		return errors.New("toolchain: a built tool specification is required")
	}
	id := spec.Name()
	if _, exists := catalog.tools[id]; exists {
		return fmt.Errorf("toolchain: duplicate tool %q", id)
	}
	if reflect.TypeFor[C]().Kind() == reflect.Interface {
		return fmt.Errorf("toolchain: tool %q requires a concrete configuration type", id)
	}
	if validate == nil || bind == nil {
		return fmt.Errorf("toolchain: tool %q requires a validator and a binding function", id)
	}
	catalog.tools[id] = &configuredTool[I, C]{spec, validate, bind}
	catalog.specs = append(catalog.specs, spec)
	return nil
}

// RegisterCodecs includes all inputs in registration order. A reader needs the names and
// aliases of omitted tools too, even when no handler is available for the current run.
func (c *Catalog) RegisterCodecs(codecs *gent.CodecRegistry) error {
	for _, spec := range c.specs {
		if err := spec.RegisterCodecs(codecs); err != nil {
			return err
		}
	}
	return nil
}

// Encode checks and saves the caller's selection in order without binding handlers. It rejects
// settings that change on a JSON round trip, including an empty list that becomes nil.
func (c *Catalog) Encode(configs []ToolConfig) ([]*SavedTool, error) {
	tools := make([]*SavedTool, len(configs))
	seen := make(map[string]bool, len(configs))
	for i, config := range configs {
		if missingConfig(config) {
			return nil, fmt.Errorf("toolchain: missing configuration at index %d", i)
		}
		id := config.ToolId()
		tool, err := c.selectTool(id, seen)
		if err != nil {
			return nil, err
		}
		raw, err := tool.encode(config)
		if err != nil {
			return nil, fmt.Errorf("toolchain: encode tool %q configuration: %w", id, err)
		}
		tools[i] = &SavedTool{Id: id, Config: raw}
	}
	return tools, nil
}

// Build checks the entire selection before binding any handlers. An empty list gives a nil
// ToolChain, as for a Runner with no tools. Omit a tool to disable calls by name.
func (c *Catalog) Build(tools []*SavedTool) (gent.ToolChain, error) {
	if len(tools) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(tools))
	bindings := make([]toolBinding, len(tools))
	for i, saved := range tools {
		if saved == nil {
			return nil, fmt.Errorf("toolchain: missing saved tool at index %d", i)
		}
		tool, err := c.selectTool(saved.Id, seen)
		if err != nil {
			return nil, err
		}
		bindings[i], err = tool.prepare(saved.Config)
		if err != nil {
			return nil, fmt.Errorf("toolchain: load tool %q configuration: %w", saved.Id, err)
		}
	}
	chain := New()
	for _, bind := range bindings {
		if err := bind(chain); err != nil {
			return nil, err
		}
	}
	return chain, nil
}

func (c *Catalog) selectTool(id string, seen map[string]bool) (catalogTool, error) {
	tool, found := c.tools[id]
	if !found {
		return nil, fmt.Errorf("toolchain: unknown tool %q", id)
	}
	if seen[id] {
		return nil, fmt.Errorf("toolchain: duplicate selection of tool %q", id)
	}
	seen[id] = true
	return tool, nil
}

// A catalog can hold different input and configuration types. Keep both types together from
// the first check through binding so model arguments cannot supply application settings.
type catalogTool interface {
	encode(ToolConfig) (json.RawMessage, error)
	prepare(json.RawMessage) (toolBinding, error)
}

type toolBinding func(*Registry) error

type configuredTool[I any, C ToolConfig] struct {
	spec     *gent.ToolSpec[I]
	validate func(C) error
	bind     func(C) gent.ToolHandler[I]
}

func (t *configuredTool[I, C]) encode(config ToolConfig) (json.RawMessage, error) {
	typed, ok := config.(C)
	if !ok {
		return nil, fmt.Errorf("got %T, want %s", config, reflect.TypeFor[C]())
	}
	if err := t.validate(typed); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(typed)
	if err != nil {
		return nil, err
	}
	// JSON tags can silently remove a permission or turn an explicit empty list into nil.
	// Validate the stored form before admission. Never bind it to find out what changed.
	saved, err := t.decode(raw)
	if err != nil {
		return nil, err
	}
	if saved.IsDeprecated() != typed.IsDeprecated() {
		return nil, errors.New("JSON does not preserve the tool's deprecation status")
	}
	if !reflect.DeepEqual(saved, typed) {
		return nil, fmt.Errorf("JSON does not preserve the settings of %T", typed)
	}
	return raw, nil
}

func (t *configuredTool[I, C]) prepare(raw json.RawMessage) (toolBinding, error) {
	config, err := t.decode(raw)
	if err != nil {
		return nil, err
	}
	if err := t.validate(config); err != nil {
		return nil, err
	}
	deprecated := config.IsDeprecated()
	return func(chain *Registry) error {
		handler := t.bind(config)
		if handler == nil {
			return fmt.Errorf("toolchain: tool %q binding returned a nil handler", t.spec.Name())
		}
		tool := t.spec.Bind(handler)
		if deprecated {
			chain.RegisterDeprecatedTool(tool)
		} else {
			chain.RegisterTool(tool)
		}
		return nil
	}, nil
}

func (t *configuredTool[I, C]) decode(raw json.RawMessage) (C, error) {
	var config C
	if err := decodeToolConfig(raw, &config); err != nil {
		return config, err
	}
	if id := config.ToolId(); id != t.spec.Name() {
		return config, fmt.Errorf("configuration identifies tool %q", id)
	}
	return config, nil
}

func missingConfig(config ToolConfig) bool {
	if config == nil {
		return true
	}
	value := reflect.ValueOf(config)
	switch value.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		return value.IsNil()
	default:
		return false
	}
}
