package compaction_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/compaction"
	core "github.com/rickchristie/gent/internal/core"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type policyFunc func(context.Context, *gent.CompactionSession) (*gent.CompactionPlan, error)

func (p policyFunc) Compact(ctx context.Context, s *gent.CompactionSession) (
	*gent.CompactionPlan, error,
) {
	return p(ctx, s)
}

// Build the same complete request as the standard strategy for custom selection tests.
func summaryInput(s *gent.CompactionSession, source gent.Messages, prompt string) (
	gent.Messages, error,
) {
	messages, err := s.SummaryMessages(source)
	if err != nil {
		return nil, err
	}
	return append(messages, s.Message(human(prompt))), nil
}

func messageText(selection gent.Messages) []string {
	var text []string
	for _, m := range selection {
		text = append(text, gent.ContentText(m.Parts()))
	}
	return text
}

func overwrite(messages gent.Messages) {
	slices.Reverse(messages)
	clear(messages)
	messages = append(messages, nil)
	clear(messages)
}

func TestIndependentSelectionsAndAcceptedEdits(t *testing.T) {
	var old *gent.CompactionMessage
	var call *gent.ToolCall
	var previous *gent.CompactionSession
	var steps int
	strategy := policyFunc(func(ctx context.Context, s *gent.CompactionSession) (
		*gent.CompactionPlan, error,
	) {
		steps++
		if steps == 2 {
			assert.Empty(t, s.Task)
			assert.Empty(t, s.Users)
			assert.Len(t, s.ActiveSummaries, 1)
			assert.Len(t, s.Work, 2)
			_, err := s.Compose(gent.Messages{old})
			assert.EqualError(t, err, "gent: foreign compaction message at position 0")
			_, err = s.Summarize(ctx, gent.Messages{old}, &gent.SummaryOptions{ModelId: "summary"})
			assert.EqualError(t, err, "gent: foreign compaction message at position 0")
			_, err = s.Intersect(s.Work, old)
			assert.EqualError(t, err, "gent: foreign compaction target at position 0")
			_, err = s.Exchange(call)
			assert.EqualError(t, err, "gent: tool call belongs to another session or archive")
			_, err = previous.Compose()
			assert.EqualError(t, err, "gent: compaction session has ended")
			return s.Compose(s.ActiveSummaries)
		}
		previous = s
		initial := []string{"Ask.", "A0", "Also.", "Same"}
		assert.Equal(t, initial, messageText(s.Task))
		old, _ = s.GetLatest(s.Task, memoryKey)
		require.NotNil(t, old)
		assert.False(t, old.IsSteering())
		assert.Equal(t, gent.ChatMessageTypeHuman, old.Role())
		_, found := s.GetLatest(s.Users, memoryKey)
		assert.False(t, found)
		_, err := s.Compose(s.Users, s.Task)
		assert.Regexp(t, `^gent: duplicate source "[^"]+" at positions 0 and 2$`, err)
		_, err = s.Summarize(ctx, s.InOrder(s.Users, s.Users), nil)
		assert.Regexp(t, `^gent: duplicate source "[^"]+" at positions 0 and 1$`, err)
		_, err = s.Replace(s.Task, s.Users[0], gent.TextPart("Different"))
		assert.EqualError(t, err, "gent: only application text can be replaced")
		first, err := s.Replace(s.Task, old, gent.TextPart("First"))
		require.NoError(t, err)
		reverted, err := s.Replace(first, first[1], old.Parts()...)
		require.NoError(t, err)
		assert.Same(t, old, reverted[1])
		other, err := s.Replace(s.Task, old, gent.TextPart("Other"))
		require.NoError(t, err)
		_, err = s.Compose(first[1:2], other[1:2])
		assert.Regexp(t, `^gent: duplicate source "[^"]+" at positions 0 and 1$`, err)
		_, err = s.Compose(s.Task[1:2], other[1:2])
		assert.Regexp(t, `^gent: duplicate source "[^"]+" at positions 0 and 1$`, err)
		_, err = s.Replace(first, old, gent.TextPart("Stale"))
		assert.EqualError(t, err, "gent: target message is absent or stale")
		_, err = s.Remove(first, old)
		assert.Regexp(t, `^gent: conflicting versions of source "[^"]+"$`, err)
		_, err = s.Intersect(first, old)
		assert.Regexp(t, `^gent: conflicting versions of source "[^"]+"$`, err)
		common, err := s.Intersect(first, first[2], first[0], first[2], s.Work[0])
		require.NoError(t, err)
		assert.Equal(t, gent.Messages{first[0], first[2]}, common)
		unique, err := s.Remove(first, first[0], first[0])
		require.NoError(t, err)
		assert.Equal(t, first[1:], unique)
		newVersion, ok := s.GetLatest(first, memoryKey)
		require.True(t, ok)
		assert.Same(t, first[1], newVersion)
		otherInput, err := s.Remove(first, first...)
		require.NoError(t, err)
		task, err := s.Intersect(first, first...)
		require.NoError(t, err)
		assert.Empty(t, otherInput)
		assert.Equal(t, first, task)
		overwrite(task)
		assert.Equal(t, []string{"Ask.", "First", "Also.", "Same"}, messageText(first))
		assert.Equal(t, []string{"Ask.", "Other", "Also.", "Same"}, messageText(other))

		// Exercise both overwrites and capacity reuse. A full slice expression alone
		// would still let a caller replace an element in a different selection.
		spare := make(gent.Messages, len(s.Task), 20)
		copy(spare, s.Task)
		unchanged, err := s.Replace(spare, old, old.Parts()...)
		require.NoError(t, err)
		kept, err := s.Retain(spare, nil)
		require.NoError(t, err)
		copyOfTask, err := s.Remove(spare)
		require.NoError(t, err)
		before, after := s.Split(spare, 2)
		all, empty := s.Split(spare, 0)
		_, allRecent := s.Split(spare, 50)
		assert.Empty(t, empty)
		for _, result := range []gent.Messages{unchanged, kept, copyOfTask, before, after, all,
			allRecent, s.InOrder(spare), other} {
			overwrite(result)
			assert.Equal(t, initial, messageText(spare))
			assert.Equal(t, initial, messageText(s.Task))
		}
		overwrite(s.Users)
		assert.Equal(t, initial, messageText(s.Task))
		for _, i := range []int{0, len(spare) - 1} {
			before, err := s.InsertBefore(spare, spare[i], gent.TextPart("Note"))
			require.NoError(t, err)
			assert.Equal(t, slices.Insert(slices.Clone(initial), i, "Note"), messageText(before))
			after, err := s.InsertAfter(before, spare[i], gent.TextPart("Note"))
			require.NoError(t, err)
			assert.True(t, after[i].IsSteering())
			assert.Equal(t, slices.Insert(messageText(before), i+2, "Note"), messageText(after))
			overwrite(after)
			overwrite(before)
		}
		assert.Equal(t, initial, messageText(spare))
		_, err = s.InsertBefore(spare, old, &gent.ModelToolCallRequest{})
		assert.EqualError(t, err, "gent: part 0 is not tool content (*gent.ModelToolCallRequest)")
		_, err = s.InsertAfter(spare, old)
		assert.EqualError(t, err, "gent: insertion requires content")

		call = s.ToolCalls(s.Work).Last()
		require.NotNil(t, call)
		exchange, err := s.Exchange(call)
		require.NoError(t, err)
		assert.Equal(t, s.Work, exchange)
		_, err = s.Summarize(ctx, exchange[:1], &gent.SummaryOptions{ModelId: "summary"})
		assert.EqualError(t, err, "gent: incomplete or reordered message group at position 0")
		// Request edits obey the same group boundaries as the source conversation.
		prepared, err := s.SummaryMessages(exchange)
		require.NoError(t, err)
		require.Len(t, prepared, 3)
		options := &gent.SummaryOptions{ModelId: "summary"}
		_, err = s.Summarize(ctx, prepared[:2], options)
		assert.EqualError(t, err, "gent: incomplete or reordered message group at position 1")
		_, err = s.Summarize(ctx, exchange, options)
		assert.EqualError(t, err, "gent: prepare history with SummaryMessages before Summarize")
		_, err = s.SummaryMessages(prepared)
		assert.EqualError(t, err, "gent: summary request message cannot enter history")
		_, err = s.Compose(prepared[1:])
		assert.EqualError(t, err, "gent: summary request message cannot enter history")
		_, err = s.Compose(gent.Messages{s.Message(human("Summarize."))})
		assert.EqualError(t, err, "gent: summary request message cannot enter history")
		_, err = s.InsertAfter(prepared, prepared[1], gent.TextPart("Break"))
		assert.EqualError(t, err, "gent: cannot insert inside a message group")
		_, err = s.Replace(prepared, prepared[1], gent.TextPart("Change the record"))
		assert.EqualError(t, err, "gent: edit source history before preparing summary messages")
		assert.Same(t, call.Record, s.ToolCalls(prepared).Last().Record)
		emptyRequest, err := s.Summarize(ctx, nil, options)
		require.NoError(t, err)
		assert.Nil(t, emptyRequest)
		for _, part := range exchange {
			_, err := s.Intersect(exchange, part)
			assert.EqualError(t, err, "gent: incomplete or reordered message group at position 0")
			_, err = s.Remove(exchange, part)
			assert.EqualError(t, err, "gent: incomplete or reordered message group at position 0")
		}
		_, err = s.InsertAfter(exchange, exchange[0], gent.TextPart("Break"))
		assert.EqualError(t, err, "gent: cannot insert inside a message group")
		_, err = s.InsertBefore(exchange, exchange[1], gent.TextPart("Break"))
		assert.EqualError(t, err, "gent: cannot insert inside a message group")
		data, err := gent.DataPart(42)
		require.NoError(t, err)
		expanded, err := s.InsertBefore(exchange, exchange[0], data)
		require.NoError(t, err)
		expanded, err = s.InsertAfter(expanded, exchange[1], gent.TextPart("ok"))
		require.NoError(t, err)
		assert.Equal(t, []gent.ContentPart{data}, expanded[0].Parts())
		older, recent := s.Split(expanded, 2)
		assert.Len(t, older, 1)
		assert.Equal(t, exchange, recent[:2])
		removed, err := s.Remove(expanded, exchange...)
		require.NoError(t, err)
		assert.Equal(t, gent.Messages{expanded[0], expanded[3]}, removed)
		notice, err := s.Retain(exchange, &gent.RetentionPolicy{MaxBytes: 1, Marker: "!"})
		require.NoError(t, err)
		assert.Equal(t, []string{"!"}, messageText(notice))
		overwrite(exchange)
		assert.Same(t, call.Record, s.ToolCalls(s.Work).Last().Record)
		// Omit the task. It must stay absent even after a second compaction and Restore.
		messages, err := summaryInput(s, s.Work, compaction.DefaultSummarizationPrompt)
		require.NoError(t, err)
		summary, err := s.Summarize(ctx, messages, &gent.SummaryOptions{ModelId: "summary"})
		require.NoError(t, err)
		selection, err := s.InsertAfter(summary, summary[0], gent.TextPart("Reminder"))
		require.NoError(t, err)
		// The summary's own slots must not hold Gent's private group membership.
		overwrite(summary)
		plan, err := s.Compose(selection)
		overwrite(selection)
		return plan, err
	})
	w := refreshWorker(t, &renders{}, strategy)
	answer, _, err := startRefresh(t, w)
	require.NoError(t, err)
	assert.Equal(t, "Done.", answer)
	assert.Equal(t, 2, steps)
	want := [][]string{{"system Rules.", "human " + summaryText(1), "human Reminder"},
		{"system Rules.", "human " + summaryText(1)}}
	assert.Equal(t, want, requestText(w.h.ModelRequests(gent.DefaultModelId))[1:])
	for _, start := range []int{0, w.db.compacted[0]} {
		steps = 1
		fresh := refreshWorker(t, &renders{}, strategy)
		state := load(t, fresh, w.db, w.db.compacted[0], start)
		_, _, err = fresh.runner.Resume(t.Context(), state)
		require.NoError(t, err)
		assert.Equal(t, want, requestText(fresh.h.ModelRequests(gent.DefaultModelId)))
	}
}

type selectUsers func(input *gent.RetentionInput) (gent.Messages, error)

func (retainer selectUsers) Retain(input *gent.RetentionInput) (gent.Messages, error) {
	return retainer(input)
}

func TestRequiredAndCustomRetention(t *testing.T) {
	execCtx := tt.NewContext(t, &gent.Config{})
	text := func(prompt string) *gent.MessageContent {
		return &gent.MessageContent{
			Role: gent.ChatMessageTypeHuman, Parts: []gent.ContentPart{gent.TextPart(prompt)},
		}
	}
	for _, prompt := range []string{"earlier", "newest"} {
		require.NoError(t, execCtx.AppendRecord(&gent.HistoryEntry{
			Origin: gent.RecordUserInput, Messages: []*gent.MessageContent{text(prompt)},
		}, true))
	}
	require.NoError(t, execCtx.AppendRequiredRecord(&gent.HistoryEntry{
		Origin: gent.RecordSystemInjected, Messages: []*gent.MessageContent{text("Correct input.")},
	}))
	before, err := execCtx.Scratchpad()
	require.NoError(t, err)
	test := policyFunc(func(
		_ context.Context, s *gent.CompactionSession,
	) (*gent.CompactionPlan, error) {
		require.Len(t, s.Protected, 1)
		assert.True(t, s.Protected[0].IsSteering())
		_, err := s.Compose(s.Users)
		assert.EqualError(t, err, fmt.Sprintf("gent: missing protected message group %q", before[2].Id))
		rest, err := s.Remove(s.Protected, s.Protected[0])
		require.NoError(t, err)
		assert.Empty(t, rest)
		type input struct {
			max    int
			policy selectUsers
		}
		type expected struct {
			values []string
			err    string
		}
		type row struct {
			name string
			in   input
			want expected
		}
		for _, tc := range []row{
			{"too many", input{7, func(in *gent.RetentionInput) (gent.Messages, error) {
				return in.Messages, nil
			}}, expected{nil, "gent: retention exceeded its allowance or selected a notice"}},
			{"custom error", input{7, func(in *gent.RetentionInput) (gent.Messages, error) {
				return nil, errors.New("invalid policy")
			}}, expected{nil, "gent: retention strategy: invalid policy"}},
			{"reordered", input{20, func(in *gent.RetentionInput) (gent.Messages, error) {
				slices.Reverse(in.Messages)
				return in.Messages, nil
			}}, expected{nil, "gent: retention changed source identity or order"}},
			{"select earlier", input{8, func(in *gent.RetentionInput) (gent.Messages, error) {
				return in.Messages[:1], nil
			}}, expected{[]string{"!", "earlier"}, ""}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				result, err := s.Retain(s.Users, &gent.RetentionPolicy{
					MaxBytes: tc.in.max, Marker: "!", Strategy: tc.in.policy,
				})
				if tc.want.err != "" {
					assert.EqualError(t, err, tc.want.err)
				} else {
					assert.NoError(t, err)
				}
				assert.Equal(t, tc.want.values, messageText(result))
				assert.Equal(t, []string{"earlier", "newest"}, messageText(s.Users))
			})
		}
		return s.Compose(s.Protected)
	})
	_, err = core.ProposeCompaction(execCtx, test)
	require.NoError(t, err)
	after, err := execCtx.Scratchpad()
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

func TestInvalidRefreshNeverCallsSummary(t *testing.T) {
	type input struct {
		parts             []gent.ContentPart
		limit             int
		missing, noResult bool
	}
	type expected struct{ failure string }
	type row struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []row{
		{"missing", input{missing: true}, expected{`no renderer for context key "policy:memory"`}},
		{"no result", input{noResult: true},
			expected{`refresh context "policy:memory" returned no result`}},
		{"blank", input{parts: []gent.ContentPart{gent.TextPart(" ")}},
			expected{`refresh context "policy:memory": gent: empty application text`}},
		{"bad UTF-8", input{parts: []gent.ContentPart{gent.TextPart("\xff")}},
			expected{`refresh context "policy:memory": gent: application text is not valid UTF-8`}},
		{"limit", input{limit: 2, parts: []gent.ContentPart{gent.TextPart("é"), gent.TextPart("x")}},
			expected{`context "policy:memory" needs 3 bytes, limit 2`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			strategy := compaction.NewSummarization("summary")
			if !tc.in.missing {
				strategy.WithContextRefresh(memoryKey, func(
					ctx context.Context, in *gent.ContextRefreshInput,
				) (*gent.ContextRefreshResult, error) {
					if tc.in.noResult {
						return nil, nil
					}
					return &gent.ContextRefreshResult{Parts: tc.in.parts}, nil
				}, tc.in.limit)
			}
			w := refreshWorker(t, &renders{}, strategy)
			answer, result, err := startRefresh(t, w)
			row := w.db.rows[0].Batch(t, w.db.registry)
			assert.EqualError(t, err, fmt.Sprintf(
				"gent: compaction strategy %T for run %q turn %q: gent: %s",
				strategy, row.RunId, row.Checkpoint.Contexts[0].TurnId, tc.want.failure))
			assert.Nil(t, result)
			assert.Empty(t, answer)
			assert.Empty(t, w.db.compacted)
			assert.Empty(t, w.h.ModelRequests("summary"))
		})
	}
}
