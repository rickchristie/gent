package gent

import core "github.com/rickchristie/gent/internal/core"

// ToolHandler is the call function for DefineTool and ToolSpec.Bind. Bind application settings
// in the handler. Only I comes from the model.
type ToolHandler[I any] = core.ToolHandler[I]

// ToolBuilder prepares a tool before registration. Setters transfer ownership of retained values.
// A builder is for setup in one goroutine; built tools can be shared between runs.
type ToolBuilder[I any] = core.ToolBuilder[I]

// ToolSpecBuilder checks a reusable tool definition without requiring a call handler.
type ToolSpecBuilder[I any] = core.ToolSpecBuilder[I]

// ToolSpec is a read-only definition and a CodecProvider. Bind a handler only when a worker
// needs to offer the tool. Registering a specification alone does not make the tool callable.
type ToolSpec[I any] = core.ToolSpec[I]

// DefineToolSpec separates the saved input type from a worker's choice of tools. Use InputCodec
// for a stable name and InputCodecAlias for each compatible earlier name. Build checks the same
// schemas as DefineTool. Pass the result to NewConfiguredCodecRegistry before reading saved data.
func DefineToolSpec[I any](name string) *ToolSpecBuilder[I] {
	return core.DefineToolSpec[I](name)
}

// DefineTool starts a tool definition. The function can be a bound method on a service.
// Use Build to check the definition, or MustBuild for fixed application configuration.
func DefineTool[I any](name string, call ToolHandler[I]) *ToolBuilder[I] {
	return core.DefineTool[I](name, call)
}
