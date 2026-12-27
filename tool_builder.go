package gent

import (
	"context"

	core "github.com/rickchristie/gent/internal/core"
)

// ToolConfig is the application's selection of one catalog tool for a run. Use concrete
// JSON fields that preserve their values on decode. Keep clients on the handler's receiver.
type ToolConfig interface {
	// ToolId identifies the registered ToolSpec by name.
	ToolId() string
	// IsDeprecated hides the tool from the model's list. Calls by name are still allowed.
	IsDeprecated() bool
	// Validate checks settings at admission and again when a worker loads them.
	// It must leave the settings unchanged and be safe to repeat during recovery.
	Validate() error
}

// BasicToolConfig selects a catalog tool that needs no application settings.
type BasicToolConfig struct {
	Id         string `json:"id"`
	Deprecated bool   `json:"deprecated,omitempty"`
}

// ToolId returns the registered name.
func (c BasicToolConfig) ToolId() string { return c.Id }

// IsDeprecated reports whether to hide this tool from the model's list.
func (c BasicToolConfig) IsDeprecated() bool { return c.Deprecated }

// Validate has no extra rules. The catalog checks the registered name.
func (BasicToolConfig) Validate() error { return nil }

// ToolHandler receives the run's LoopData, validated model input and read-only configuration.
// Only I defines the model's arguments. Finish data changes before returning. Execute calls
// that change shared data in order. Parallel calls can overlap checkpoint capture.
type ToolHandler[I any, C ToolConfig] func(
	ctx context.Context, data LoopData, input I, config C,
) (*ToolExecutionResponse, error)

// ToolBuilder prepares a tool before registration. Setters transfer ownership of retained values.
// A builder is for setup in one goroutine; built tools can be shared between runs.
type ToolBuilder[I any] = core.ToolBuilder[I]

// ToolSpecBuilder checks a reusable tool definition without requiring a call handler.
type ToolSpecBuilder[I any] = core.ToolSpecBuilder[I]

// ToolSpec is a read-only definition and a CodecProvider. Bind a handler only when a worker
// needs to offer the tool. Registering a specification alone does not make the tool callable.
type ToolSpec[I any] = core.ToolSpec[I]

// DefineToolSpec separates the saved input type from a worker's choice of tools. Use InputCodec
// for one stable name across Go package moves. Build checks the same
// schemas as DefineTool. Pass the result to NewConfiguredCodecRegistry before reading saved data.
func DefineToolSpec[I any](name string) *ToolSpecBuilder[I] {
	return core.DefineToolSpec[I](name)
}

// DefineTool starts a tool definition for a direct call with no catalog configuration.
// The function can be a bound method on a service. Use _ LoopData for a stateless tool.
// Use Build to check the definition, or MustBuild for fixed application configuration.
func DefineTool[I any](
	name string, call func(context.Context, LoopData, I) (*ToolExecutionResponse, error),
) *ToolBuilder[I] {
	return core.DefineTool[I](name, call)
}
