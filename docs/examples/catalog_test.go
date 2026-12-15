package examples

import (
	"encoding/json"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCatalogExample(t *testing.T) {
	catalog, err := orderCatalog(&orderService{})
	require.NoError(t, err)
	saved, err := selectOrder(catalog)
	require.NoError(t, err)
	document, err := json.Marshal(saved)
	require.NoError(t, err)
	assert.Equal(t, `[{"Id":"lookup_order","Config":{"orderId":"ABC"}}]`, string(document))

	type input struct{ arguments string }
	type expected struct {
		status gent.ToolStatus
		text   string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, test := range []testCase{
		{"allowed", input{`{"id":"ABC"}`}, expected{gent.ToolExecuted, "ABC"}},
		{"blocked", input{`{"id":"XYZ"}`}, expected{gent.ToolBlocked,
			`The requested action was blocked.
This order is outside the current request.`}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var selection []*toolchain.SavedTool
			require.NoError(t, json.Unmarshal(document, &selection))
			worker, err := orderCatalog(&orderService{})
			require.NoError(t, err)
			model := &scriptModel{Calls: []*gent.ModelToolCallRequest{
				toolCall("lookup_order", test.input.arguments),
			}, Answer: "Done."}
			runner, err := catalogWorker(model, worker, selection)
			require.NoError(t, err)
			answer, _ := runText(t, runner)
			assert.Equal(t, "Done.", answer)
			require.Len(t, model.Requests, 2)
			var replies []expected
			for _, message := range model.Requests[1].Messages {
				for _, part := range message.Parts {
					if reply, ok := part.(*gent.ModelToolCallResponse); ok {
						status, _ := reply.ExecutionStatus()
						replies = append(replies, expected{status, gent.ContentTextData(reply.Parts())})
					}
				}
			}
			assert.Equal(t, []expected{test.expected}, replies)
		})
	}
}
