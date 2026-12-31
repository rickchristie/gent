package gent

import "slices"

// Resolve the prefix exactly once at admission. Continue uses the saved effective messages.
// Keep the submitted task as the source for summary calls. A caller instruction can equal
// the generated output guidance byte for byte. Filtering by text or asking a new worker's
// output processor to reconstruct the old prefix could change the caller's instructions.
func prepareTurnPrefix[T any](
	execCtx *ExecutionContext, loop Loop[T], caller []*ModelMessage,
) ([]*ModelMessage, error) {
	if !execCtx.config.IncludeOutputInstructions {
		return caller, nil
	}
	text := loop.Output().Instructions()
	if text == "" {
		return caller, nil
	}
	if err := validateWireText(text, "Output.Instructions"); err != nil {
		return nil, err
	}
	// The caller's task and the effective prefix must remain independently inspectable.
	return append(slices.Clip(caller), TextParts(ChatMessageTypeSystem, text)), nil
}
