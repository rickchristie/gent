package gent

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
)

// Validate checks the explicit output decision. A processor error must be handled before this
// method; a nil result or unclear rejection is an implementation error, not permission to retry.
func (result *OutputResult[T]) Validate() error {
	if result == nil {
		return errors.New("gent: output returned no result")
	}
	if result.Accepted {
		if len(result.Steering) != 0 {
			return errors.New("gent: accepted output contains steering")
		}
		return nil
	}
	if !UsefulSteering(result.Steering) {
		return errors.New("gent: rejected output requires useful steering")
	}
	return nil
}

// UsefulSteering checks for useful user-message content. Tool protocol parts cannot serve as
// correction instructions. Media can supply a reference example without being converted to text.
func UsefulSteering(parts []ContentPart) bool {
	useful := false
	for _, part := range parts {
		switch part := part.(type) {
		case TextContent:
			useful = useful || strings.TrimSpace(part.Text) != ""
		case *TextContent:
			useful = useful || strings.TrimSpace(part.Text) != ""
		case BinaryContent:
			useful = useful || (part.MIMEType != "" && len(part.Data) > 0)
		case *BinaryContent:
			useful = useful || (part.MIMEType != "" && len(part.Data) > 0)
		case *AttachmentRef:
			useful = useful || (part.MIMEType != "" && part.SizeBytes > 0)
		case ImageURLContent:
			useful = useful || part.URL != ""
		case *ImageURLContent:
			useful = useful || part.URL != ""
		default:
			return false
		}
	}
	return useful
}

// AcceptOutput freezes a validated typed value and its delivery content into one loop result.
// Callers do not decode or assert T. The runner saves this result before it returns T to its
// caller.
// Result codecs must be registered during setup, before model calls or application effects.
func AcceptOutput[T any](
	execCtx *ExecutionContext,
	result *OutputResult[T],
	source *ContentSource,
) (
	*AgentLoopResult,
	error,
) {
	if err := result.Validate(); err != nil {
		return nil, err
	}
	if !result.Accepted {
		return nil, errors.New("gent: cannot accept a rejected output")
	}
	value, err := execCtx.Codecs().Encode(result.Value)
	if err != nil {
		return nil, fmt.Errorf("gent: save output value: %w", err)
	}
	return &AgentLoopResult{Action: LATerminate, TerminationReason: TerminationSuccess,
		Value:         &value,
		Result:        CloneContentParts(result.Content),
		ContentSource: cloneContentSource(source)}, nil
}

// OutputValue decodes a saved successful result directly as T. It does not call the processor or
// validator. A nil pointer is a valid T; a missing typed value is a different, invalid saved state.
func OutputValue[T any](execCtx *ExecutionContext) (T, error) {
	var zero T
	value := execCtx.AcceptedValue()
	if value == nil {
		return zero, errors.New("gent: execution has no accepted typed value")
	}
	return readOutput[T](execCtx, *value, false)
}

// DecodeSavedOutput reads only the accepted value. A file reference needs the Runner's store
// and context. Never expose the private storage representation, even to a caller asking for any.
func DecodeSavedOutput(codecs *CodecRegistry, outcome *SavedOutcome) (any, error) {
	if outcome == nil || outcome.Value == nil {
		return nil, errors.New("gent: saved outcome has no accepted typed value")
	}
	decoded, err := codecs.Decode(*outcome.Value)
	if err != nil {
		return nil, fmt.Errorf("gent: decode saved output: %w", err)
	}
	if _, referenced := decoded.(attachmentOutput); referenced {
		return nil, errors.New("gent: saved output requires an attachment store. " +
			"Use Runner.GetLastTurnResult on the restored turn")
	}
	return decoded, nil
}

// OutputAs checks the same assignment for live and saved results. An accepted nil interface
// has no dynamic type, so a Go type assertion alone would reject it.
func OutputAs[T any](decoded any) (T, error) {
	if value, ok := decoded.(T); ok {
		return value, nil
	}
	var zero T
	want := reflect.TypeFor[T]()
	if decoded == nil && want.Kind() == reflect.Interface {
		return zero, nil
	}
	return zero, fmt.Errorf("gent: saved output has type %T, expected %s", decoded, want)
}

// SetAcceptedValue stores the owned value that accompanies the next successful terminal save.
// A runner checks the declared output type before calling this method. Rejection and failure paths
// must not set it. Setting a non-successful termination clears any pending value.
func (execCtx *ExecutionContext) SetAcceptedValue(value *EncodedValue) {
	execCtx.mu.Lock()
	defer execCtx.mu.Unlock()
	execCtx.acceptedValue = cloneWire(value)
}

func (execCtx *ExecutionContext) AcceptedValue() *EncodedValue {
	execCtx.mu.RLock()
	defer execCtx.mu.RUnlock()
	return cloneWire(execCtx.acceptedValue)
}
