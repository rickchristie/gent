package gent

// Output defines the answer contract. With Config.IncludeOutputInstructions, NewTurn appends
// the nonempty text from Instructions as the final system message. Keep Instructions free
// of side effects. Restore and Continue use the saved text. Configure requests native controls
// independently. Process receives a complete candidate after native completion checks.
// Implementations must support concurrent calls after configuration is complete.
type Output[T any] interface {
	Instructions() string
	Configure(request *ModelCallRequest) error
	Process(execCtx *ExecutionContext, content []ContentPart) (*OutputResult[T], error)
}

// OutputResult separates expected rejection from an operation failure. Acceptance supplies Value
// and matching delivery Content, with no Steering. Rejection requires useful Steering and leaves
// Value and Content unused. An error from Process stops execution instead of requesting correction.
type OutputResult[T any] struct {
	Accepted bool
	Value    T
	Content  []ContentPart
	Steering []ContentPart
}

type OutputValidationResult struct {
	Accepted bool
	Steering []ContentPart
}

// OutputCustomValidator validates a built-in output after its local checks. It must not change
// value, including referenced maps, slices, or pointers. Configuration must supply a rule-set name.
type OutputCustomValidator[T any] func(
	execCtx *ExecutionContext, value T,
) (*OutputValidationResult, error)
