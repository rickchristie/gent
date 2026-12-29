package compaction_test

import (
	"fmt"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/compaction"
	core "github.com/rickchristie/gent/internal/core"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The history of a custom loop can have incomplete evidence. A result belongs only to
// one request with the same ID and name in that group. Never guess by position.
func TestSummaryPairsToolAttempts(t *testing.T) {
	type input struct{ entries []*gent.HistoryEntry }
	type expected struct {
		records string
		media   []*gent.ModelMessage
		err     error
	}
	type testCase struct {
		name string
		in   input
		want expected
	}

	request := func(id, property string) gent.ModelToolCallRequest {
		return gent.ModelToolCallRequest{ID: id, Type: "function",
			FunctionCall: &gent.FunctionCall{Name: "book",
				Arguments: fmt.Sprintf(`{"property":%q}`, property)}}
	}
	reply := func(id, name, text string, media ...gent.ContentPart) gent.ContentPart {
		parts := append([]gent.ContentPart{gent.TextPart(text)}, media...)
		record, err := gent.NewToolCallRecordBuilder("logical-"+id, "worker", name).
			Execution(&gent.ToolExecutionResponse{Status: gent.ToolExecuted, Parts: parts}).
			ModelReply(id, name, parts...).Build()
		require.NoError(t, err)
		return record.Response()
	}
	exchange := func(calls []gent.ContentPart, replies ...gent.ContentPart) *gent.HistoryEntry {
		entry := &gent.HistoryEntry{Messages: []*gent.MessageContent{
			{Role: gent.ChatMessageTypeAI, Parts: calls},
		}}
		if len(replies) > 0 {
			entry.Messages = append(entry.Messages, &gent.MessageContent{
				Role: gent.ChatMessageTypeTool, Parts: replies})
		}
		return entry
	}

	a, b, c := request("a", "A"), request("b", "B"), request("c", "C")
	photoA := gent.ImageURLPart("https://example.com/A.png")
	photoC := gent.ImageURLPart("https://example.com/C.png")
	cached := &gent.CachedContent{ContentPart: &b, CacheControl: &gent.CacheControl{Type: "ephemeral"}}
	const start = `### Message 1
Source: Agent execution
Retention: Omitted after compaction

Role: ai
`
	for _, tc := range []testCase{
		{"three calls with reversed replies and media", input{[]*gent.HistoryEntry{
			exchange([]gent.ContentPart{a, cached, &c}, reply("c", "book", "Booked C", photoC),
				reply("b", "book", "Rejected B"), reply("a", "book", `Booked A
Receipt 007`, photoA)),
		}}, expected{start + `Tool call "a": book
  Requested arguments: {"property":"A"}
  Tool result for "a": Booked A
    Receipt 007
Tool call "b": book
  Requested arguments: {"property":"B"}
  Tool result for "b": Rejected B
Tool call "c": book
  Requested arguments: {"property":"C"}
  Tool result for "c": Booked C

`, []*gent.ModelMessage{
			{Role: gent.ChatMessageTypeHuman, Parts: []gent.ContentPart{
				gent.TextPart(
					`Attached context from selected record 1, message 1, role tool, tool result "c" (book):`),
				photoC}},
			{Role: gent.ChatMessageTypeHuman, Parts: []gent.ContentPart{
				gent.TextPart(
					`Attached context from selected record 1, message 1, role tool, tool result "a" (book):`),
				photoA}},
		}, nil}},
		{"missing result and reused ID in next exchange", input{[]*gent.HistoryEntry{
			exchange([]gent.ContentPart{a}),
			exchange([]gent.ContentPart{request("a", "D")}, reply("a", "book", "Booked D")),
		}}, expected{start + `Tool call "a": book
  Requested arguments: {"property":"A"}
  No unique matching result in this record. Outcome unknown.

### Message 2
Source: Agent execution
Retention: Omitted after compaction

Role: ai
Tool call "a": book
  Requested arguments: {"property":"D"}
  Tool result for "a": Booked D

`, nil, nil}},
		{"ambiguous requests and different tool", input{[]*gent.HistoryEntry{
			exchange([]gent.ContentPart{a, request("a", "D"), b},
				reply("a", "book", "Booked"), reply("b", "quote", "500")),
		}}, expected{start + `Tool call "a": book
  Requested arguments: {"property":"A"}
  No unique matching result in this record. Outcome unknown.
Tool call "a": book
  Requested arguments: {"property":"D"}
  No unique matching result in this record. Outcome unknown.
Tool call "b": book
  Requested arguments: {"property":"B"}
  No unique matching result in this record. Outcome unknown.
Role: tool
Unpaired tool result "a": book
Booked
Unpaired tool result "b": quote
500

`, nil, nil}},
		{"conflicting replies", input{[]*gent.HistoryEntry{
			exchange([]gent.ContentPart{a}, reply("a", "book", "Created"), reply("a", "book", "Denied")),
		}}, expected{start + `Tool call "a": book
  Requested arguments: {"property":"A"}
  No unique matching result in this record. Outcome unknown.
Role: tool
Unpaired tool result "a": book
Created
Unpaired tool result "a": book
Denied

`, nil, nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := tt.NewMockModel().AddResponse("Recorded.", 1, 1)
			execCtx := tt.NewContext(t, &gent.Config{Runtime: tt.Runtime(model)})
			for _, entry := range tc.in.entries {
				require.NoError(t, execCtx.AppendRecord(entry, true))
			}
			before, err := execCtx.Scratchpad()
			require.NoError(t, err)
			_, err = core.ProposeCompaction(execCtx,
				compaction.NewSummarization(gent.DefaultModelId))
			require.Equal(t, tc.want.err, err)
			prompt := fmt.Sprintf(compaction.DefaultSummarizationUserPrompt,
				`## Existing Summary

None (first compaction).`, tc.want.records)
			want := []*gent.ModelMessage{
				gent.TextParts(gent.ChatMessageTypeSystem, compaction.DefaultSummarizationSystemPrompt),
				human(prompt),
			}
			assert.Equal(t, [][]*gent.ModelMessage{append(want, tc.want.media...)},
				model.CapturedMessages)
			after, err := execCtx.Scratchpad()
			require.NoError(t, err)
			assert.Equal(t, before, after)
		})
	}
}
