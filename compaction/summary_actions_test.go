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
		messages []*gent.ModelMessage
		err      error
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
	ai := func(parts ...gent.ContentPart) *gent.ModelMessage {
		return &gent.ModelMessage{Role: gent.ChatMessageTypeAI, Parts: parts}
	}
	tool := func(parts ...gent.ContentPart) *gent.ModelMessage {
		return &gent.ModelMessage{Role: gent.ChatMessageTypeTool, Parts: parts}
	}
	unknown := func(id, property string) gent.ContentPart {
		return gent.TextPart(fmt.Sprintf(`Tool call %q: book
Requested arguments: {"property":%q}
No unique matching result in this group. Outcome unknown.
`, id, property))
	}
	orphan := func(id, name string) gent.ContentPart {
		return gent.TextPart(fmt.Sprintf(`
Unpaired tool result %q (%s):
`, id, name))
	}
	prompt := human(compaction.DefaultSummarizationPrompt)
	bookedA := reply("a", "book", `Booked A
Receipt 007`, photoA)
	bookedC := reply("c", "book", "Booked C", photoC)
	rejectedB := reply("b", "book", "Rejected B")
	bookedD := reply("a", "book", "Booked D")
	for _, tc := range []testCase{
		{"three calls with reversed replies and media", input{[]*gent.HistoryEntry{
			exchange([]gent.ContentPart{a, cached, &c}, bookedC, rejectedB, bookedA),
		}}, expected{[]*gent.ModelMessage{ai(a, cached, &c), tool(bookedC, rejectedB, bookedA), prompt},
			nil}},
		{"missing result and reused ID in next exchange", input{[]*gent.HistoryEntry{
			exchange([]gent.ContentPart{a}),
			exchange([]gent.ContentPart{request("a", "D")}, bookedD),
		}}, expected{[]*gent.ModelMessage{ai(unknown("a", "A")), ai(request("a", "D")),
			tool(bookedD), prompt}, nil}},
		{"ambiguous requests and different tool", input{[]*gent.HistoryEntry{
			exchange([]gent.ContentPart{a, request("a", "D"), b},
				reply("a", "book", "Booked"), reply("b", "quote", "500")),
		}}, expected{[]*gent.ModelMessage{
			ai(unknown("a", "A"), unknown("a", "D"), unknown("b", "B")),
			ai(orphan("a", "book"), gent.TextPart("Booked"), orphan("b", "quote"),
				gent.TextPart("500")), prompt}, nil}},
		{"conflicting replies", input{[]*gent.HistoryEntry{
			exchange([]gent.ContentPart{a}, reply("a", "book", "Created"), reply("a", "book", "Denied")),
		}}, expected{[]*gent.ModelMessage{ai(unknown("a", "A")),
			ai(orphan("a", "book"), gent.TextPart("Created"), orphan("a", "book"),
				gent.TextPart("Denied")), prompt}, nil}},
		{"valid pairs survive a mismatched parallel reply", input{[]*gent.HistoryEntry{
			exchange([]gent.ContentPart{a, cached, &c}, bookedC,
				reply("b", "quote", "500", photoC), bookedA),
		}}, expected{[]*gent.ModelMessage{
			ai(a, unknown("b", "B"), &c), tool(bookedC, bookedA),
			ai(orphan("b", "quote"), gent.TextPart("500"), photoC),
			prompt}, nil}},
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
			assert.Equal(t, [][]*gent.ModelMessage{tc.want.messages}, model.CapturedMessages)
			after, err := execCtx.Scratchpad()
			require.NoError(t, err)
			assert.Equal(t, before, after)
		})
	}
}
