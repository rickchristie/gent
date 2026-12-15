package gent

import "reflect"

// DynamicOutput keeps the concrete type check across restore, even though the worker uses
// Output[any]. The ordinary processor still owns validation, steering and delivery content.
type DynamicOutput struct {
	dynamicProcessor
	valueType reflect.Type
}

func AdaptOutput[T any](processor Output[T]) *DynamicOutput {
	return &DynamicOutput{outputAdapter[T]{processor}, reflect.TypeFor[T]()}
}

type dynamicProcessor interface{ Output[any] }

type outputAdapter[T any] struct{ Output[T] }

func (a outputAdapter[T]) Process(
	execCtx *ExecutionContext, parts []ContentPart,
) (*OutputResult[any], error) {
	result, err := a.Output.Process(execCtx, parts)
	if err != nil || result == nil {
		return nil, err
	}
	adapted := &OutputResult[any]{
		Accepted: result.Accepted, Content: result.Content, Steering: result.Steering,
	}
	if result.Accepted {
		adapted.Value = result.Value
	}
	return adapted, nil
}
