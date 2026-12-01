package gent

import (
	"fmt"
	"reflect"
)

// A typed result can have bytes inside a slice, a struct, or an application codec. Keep its
// original encoded shape. Restore checks its type without opening a file. A caller asking for
// T gets the complete value through the original codec, including its validation.
type attachmentOutput struct {
	TypeName string
	Header   EncodedValue
	Body     *NativeFileItem
}

func (execCtx *ExecutionContext) saveStepFiles(step *AgentLoopResult) (*AgentLoopResult, error) {
	files := execCtx.attachments(false)
	parts, changed, err := files.parts(step.Result)
	if err != nil {
		return nil, err
	}
	refusal, _, err := files.refusal(step.Refusal)
	if err != nil {
		return nil, err
	}
	if len(files.known) == 0 {
		return step, nil
	}
	copy := *step
	copy.Refusal = refusal
	if changed {
		copy.Result = parts
	}
	if step.Value == nil {
		return &copy, nil
	}
	body, err := files.splitNativeItem(step.Value.Data)
	if err != nil || body == nil {
		return &copy, err
	}
	value, err := execCtx.Codecs().Decode(*step.Value)
	if err != nil {
		return nil, err
	}
	name, err := execCtx.Codecs().typeName(reflect.TypeOf(value))
	if err != nil {
		return nil, err
	}
	header := *step.Value
	header.Data = nil
	saved, err := execCtx.Codecs().Encode(attachmentOutput{name, header, body})
	if err != nil {
		return nil, err
	}
	copy.Value = &saved
	return &copy, nil
}

func readOutput[T any](execCtx *ExecutionContext, encoded EncodedValue, inspect bool) (T, error) {
	var zero T
	decoded, err := execCtx.Codecs().Decode(encoded)
	if err != nil {
		return zero, err
	}
	want := reflect.TypeFor[T]()
	if stored, ok := decoded.(attachmentOutput); ok {
		decoder := valueDecoder{CodecRegistry: execCtx.Codecs()}
		typ, err := decoder.resolveType(stored.TypeName)
		if err != nil {
			return zero, err
		}
		if !typ.AssignableTo(want) || stored.Body == nil {
			return zero, fmt.Errorf("gent: invalid referenced output for %v, saved %v", want, typ)
		}
		if inspect {
			return zero, nil
		}
		stored.Header.Data, err = execCtx.attachments(true).expandNativeItem(stored.Body)
		if err != nil {
			return zero, err
		}
		decoded, err = execCtx.Codecs().Decode(stored.Header)
		if err != nil {
			return zero, err
		}
	}
	if decoded == nil && want.Kind() == reflect.Interface {
		return zero, nil
	}
	value, ok := decoded.(T)
	if !ok {
		return zero, fmt.Errorf("gent: saved output has type %T, expected %s", decoded, want)
	}
	return value, nil
}
