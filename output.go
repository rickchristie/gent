package gent

import (
	core "github.com/rickchristie/gent/internal/core"
)

// Output defines the answer contract. With Config.IncludeOutputInstructions, NewTurn appends
// the nonempty text from Instructions as the final system message. Keep Instructions free
// of side effects. Restore and Continue use the saved text. Configure requests native controls
// independently. Process receives a complete candidate after native completion checks.
// Processing and validation can repeat if the worker stops before acceptance. Keep external
// writes in managed tools that can check the outcome of an interrupted call. Once the answer
// is accepted, restoration reads the saved value without running these callbacks again.
// Implementations must support concurrent calls after configuration is complete.
type Output[T any] = core.Output[T]

// OutputResult separates expected rejection from an operation failure. Acceptance supplies Value
// and matching delivery Content, with no Steering. Rejection requires useful Steering and leaves
// Value and Content unused. An error from Process stops execution instead of requesting correction.
type OutputResult[T any] = core.OutputResult[T]

type OutputValidationResult = core.OutputValidationResult

// OutputCustomValidator validates a built-in output after its local checks. It must not change
// value, including referenced maps, slices, or pointers. Configuration must supply a rule-set name.
type OutputCustomValidator[T any] = core.OutputCustomValidator[T]
