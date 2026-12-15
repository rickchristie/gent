package genttest

import (
	"errors"
	"fmt"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestManagedToolsAndScriptPositionSurviveReplacement(t *testing.T) {
	failure := errors.New("lookup unavailable")
	steps := Script{
		HistoryMessage{Role: gent.ChatMessageTypeAI,
			Parts: []gent.ContentPart{gent.TextPart("Checking policy.")}},
		ToolCall{Name: "lookup", Err: failure},
		ToolCall{Name: "lookup", Result: []gent.ContentPart{gent.TextPart("allowed")}},
		Stop{},
		Answer{Text: "Approved."},
	}
	run := Record(t, Scenario{Steps: steps})
	require.NoError(t, run.Err)
	require.Equal(t, gent.ExecutionPaused, run.Result.Status)
	view := run.RunView(t)
	var toolErrors []string
	for _, event := range view.Activity {
		if call, ok := event.Payload.(*gent.AfterToolCallEvent); ok {
			assert.Equal(t, "lookup", call.ToolName)
			message := ""
			if call.Error != nil {
				message = call.Error.Error()
			}
			toolErrors = append(toolErrors, message)
		}
	}
	assert.Equal(t, []string{"lookup unavailable", ""}, toolErrors)
	for _, row := range run.Rows() {
		t.Run(fmt.Sprint(row.Receipt.LastEventSequenceNumber), func(t *testing.T) {
			// A new fixture runner has no memory of the old script index or tool execution.
			runner := fixtureRunner(steps, &gent.Config{AttachmentStore: run.Files}, nil)
			prefix := run.Through(t, row.Receipt.LastEventSequenceNumber)
			restored, err := runner.Restore(t.Context(), prefix.RunState(t))
			require.NoError(t, err)
			require.Equal(t, gent.RestoreReady, restored.Status)
			defer restored.Context.Release()
			value, result, err := runner.Continue(restored.Context)
			require.NoError(t, err)
			if result.Status == gent.ExecutionPaused {
				value, result, err = runner.Continue(restored.Context)
				require.NoError(t, err)
			}
			assert.Equal(t, "Approved.", value)
			assert.Equal(t, gent.ExecutionFinished, result.Status)
		})
	}
}
