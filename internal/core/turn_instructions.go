package gent

import (
	"errors"
	"slices"
)

// The presence of this checkpoint entry means Gent supplied the last system message.
// Its boolean preserves a nil caller prefix across turns that inherit the instructions.
// Earlier checkpoints have no entry, so all their instructions belong to the caller.
const outputInstructionsState = "gent:output_instructions"

type turnPrefix struct {
	Messages     []*ModelMessage
	outputMarker *EncodedValue
}

// PrepareTurnPrefix also lets genttest report the prefix for its selected output before
// admission. The Runner saves the prefix and its marker together. Continue never consults
// the current output for guidance.
func PrepareTurnPrefix[T any](
	execCtx *ExecutionContext, loop Loop[T], caller []*ModelMessage,
) (turnPrefix, error) {
	var text string
	if execCtx.config.IncludeOutputInstructions {
		text = loop.Output().Instructions()
		if err := validateWireText(text, "Output.Instructions"); err != nil {
			return turnPrefix{}, err
		}
	}
	if caller == nil {
		var err error
		caller, err = execCtx.inheritedInstructions(text != "")
		if err != nil {
			return turnPrefix{}, err
		}
	}
	if text == "" {
		return turnPrefix{Messages: caller}, nil
	}
	marker, err := execCtx.Codecs().Encode(caller == nil)
	if err != nil {
		return turnPrefix{}, err
	}
	// Earlier checkpoints and readers can still hold the old prefix. Share its frozen
	// messages but never append into its backing array.
	messages := append(slices.Clip(caller), TextParts(ChatMessageTypeSystem, text))
	return turnPrefix{Messages: messages, outputMarker: &marker}, nil
}

func (execCtx *ExecutionContext) inheritedInstructions(addingOutput bool) ([]*ModelMessage, error) {
	execCtx.run.mu.RLock()
	prefix := execCtx.Instructions()
	marker, generated := execCtx.state[outputInstructionsState]
	execCtx.run.mu.RUnlock()
	if !generated {
		return prefix, nil
	}
	// Text equality cannot identify the source. A caller can supply the same words,
	// and the next worker can use a different output schema.
	value, err := execCtx.Codecs().Decode(marker)
	if err != nil {
		return nil, err
	}
	wasNil, ok := value.(bool)
	if !ok || len(prefix) == 0 || wasNil && len(prefix) != 1 {
		return nil, errors.New("gent: invalid output instruction checkpoint")
	}
	if wasNil {
		return nil, nil
	}
	caller := prefix[:len(prefix)-1]
	if !addingOutput {
		// Without a fresh append the old backing array would keep the previous schema alive.
		return slices.Clone(caller), nil
	}
	return caller, nil
}
