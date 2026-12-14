package schema

import (
	"fmt"
	"math/big"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"golang.org/x/text/message"
)

// The validator checks rational numbers but formats bounds as float64. An overflow by
// one can then look like equality. Format a copy so errors.As and safe tool corrections
// still see the original kinds, including the children of nullable fields.
func exactBounds(failure *jsonschema.ValidationError) *jsonschema.ValidationError {
	out := *failure
	var got, want *big.Rat
	switch k := failure.ErrorKind.(type) {
	case *kind.Minimum:
		got, want = k.Got, k.Want
	case *kind.Maximum:
		got, want = k.Got, k.Want
	case *kind.ExclusiveMinimum:
		got, want = k.Got, k.Want
	case *kind.ExclusiveMaximum:
		got, want = k.Got, k.Want
	}
	if got != nil && got.IsInt() && want.IsInt() {
		out.ErrorKind = integerBoundError{failure.ErrorKind, got.Num(), want.Num()}
	}
	if len(failure.Causes) > 0 {
		out.Causes = make([]*jsonschema.ValidationError, len(failure.Causes))
		for i, cause := range failure.Causes {
			out.Causes[i] = exactBounds(cause)
		}
	}
	return &out
}

type integerBoundError struct {
	jsonschema.ErrorKind
	got, want *big.Int
}

func (e integerBoundError) LocalizedString(*message.Printer) string {
	return fmt.Sprintf("%s: got %s, want %s", e.KeywordPath()[0], e.got, e.want)
}
