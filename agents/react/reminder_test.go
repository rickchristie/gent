package react

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/rickchristie/gent"
	agentutil "github.com/rickchristie/gent/agents"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReminderWrapper(t *testing.T) {
	type input struct {
		wrap     func(string) string
		repeated bool
		message  string
	}
	type expected struct{ message, failure string }
	type testCase struct {
		name string
		in   input
		want expected
	}
	const length = "Shorten the answer."
	const tagged = `<system_error>
Shorten the answer.
</system_error>`
	plain := func(s string) string { return s }
	mark := func(s string) string { return "Reminder: " + s }
	assert.Equal(t, tagged, DefaultReminderWrapper(length))
	assert.PanicsWithValue(t, "gent: nil reminder wrapper", func() {
		NewLoop(gent.DefaultModelId, output.NewTextOutput()).WithReminderWrapper(nil)
	})
	for _, tc := range []testCase{
		{"default", input{}, expected{message: tagged}},
		{"length", input{wrap: mark}, expected{message: "Reminder: " + length}},
		{"identity", input{wrap: plain}, expected{message: length}},
		{"neutral reminder", input{mark, true, ""},
			expected{message: "Reminder: " + agentutil.DefaultRecoverMessage}},
		{"literal reminder", input{mark, true, "Change approach. Keep {block} and {count}."},
			expected{message: "Reminder: Change approach. Keep {block} and {count}."}},
		{"empty", input{wrap: func(string) string { return "" }},
			expected{failure: "Response exceeded max length"}},
		{"blank", input{func(string) string { return " " }, true, ""},
			expected{failure: "Repetition loop detected"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loop := NewLoop(gent.DefaultModelId, output.NewTextOutput()).
				WithResponseTooLongMessage(length)
			if tc.in.wrap != nil {
				loop.WithReminderWrapper(tc.in.wrap)
			}
			reply := "Too long for the requested limit."
			if tc.in.repeated {
				cfg := agentutil.DefaultRepetitionConfig()
				const block = "The observation deck is open. Rent < 500 and area > 40."
				cfg.BlockSize = len(block)
				cfg.RecoverMessage = tc.in.message
				loop.WithRepetitionConfig(cfg)
				reply = strings.Repeat(block, 5)
			} else {
				loop.WithMaxResponseChars(8)
			}
			model := newMockModel(nativeTestResponse(answerChoice(reply)),
				nativeTestResponse(answerChoice("Done.")))
			store := &testRecorder{}
			runner, execCtx := newTestExecution(t, loop, &gent.Config{
				Runtime: tt.Runtime(model), Recorder: store,
			})
			task := gent.NewTask(gent.TextPart("Check."))
			answer, result, err := runner.NewTurn(execCtx, task)
			if tc.want.failure != "" {
				assert.EqualError(t, err, fmt.Sprintf(
					"gent: Loop.Next %T failed in run %q turn %q iteration 1: "+
						"gent: ReAct reminder wrapper returned blank text for %q",
					loop, execCtx.RunId(), execCtx.TurnId(), tc.want.failure))
				assert.Empty(t, answer)
				assert.Nil(t, result)
				assert.Nil(t, store.state.CurrentTurnOutcome())
				assert.Len(t, store.view.History.Entries, 1)
				assert.Len(t, model.capturedMessages, 1)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "Done.", answer)
			require.Len(t, model.capturedMessages, 2)
			assert.Equal(t, []*gent.ModelMessage{task.Messages[0],
				gent.TextParts(gent.ChatMessageTypeHuman, tc.want.message)}, model.capturedMessages[1])
		})
	}
}

type reminderStore struct {
	testRecorder
	first []byte
	lost  error
}

func (s *reminderStore) Save(ctx context.Context, batch *gent.SaveBatch,
	capture func() (*gent.RunState, error),
) error {
	if err := s.testRecorder.Save(ctx, batch, capture); err != nil {
		return err
	}
	if len(s.batches) == 1 {
		first, err := s.codecs.MarshalRunState(s.state)
		if err != nil {
			return err
		}
		s.first = first
	}
	if batch.Checkpoint.Phase == gent.PhaseIterationCompleted {
		return s.lost
	}
	return nil
}

func TestAcceptedReminderKeepsWrapper(t *testing.T) {
	type input struct {
		reply string
		max   int
	}
	type expected struct{ reminder string }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, tc := range []testCase{
		{"length", input{"Response too long.", 8}, expected{`Please revise.
  Shorter, please.`}},
		{"repetition", input{strings.Repeat("abcdefghi", 5), 0}, expected{`Please revise.
  Change course.`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkAcceptedReminder(t, tc.input.reply, tc.input.max, tc.expected.reminder)
		})
	}
}

func checkAcceptedReminder(t *testing.T, reply string, maxBytes int, reminder string) {
	t.Helper()
	store := &reminderStore{lost: errors.New("lost iteration acknowledgement")}
	store.codecs = gent.NewCodecRegistry()
	cfg := agentutil.DefaultRepetitionConfig()
	cfg.BlockSize = 9
	cfg.RecoverMessage = "Change course."
	loop := NewLoop(gent.DefaultModelId, output.NewTextOutput()).WithMaxResponseChars(maxBytes).
		WithRepetitionConfig(cfg).
		WithResponseTooLongMessage("Shorter, please.").
		WithReminderWrapper(func(message string) string {
			return `Please revise.
  ` + message
		})
	model := newMockModel(nativeTestResponse(answerChoice(reply)))
	runner, execCtx := newTestExecution(t, loop, &gent.Config{
		Recorder: store, Codecs: store.codecs, Runtime: tt.Runtime(model),
	})
	task := gent.NewTask(gent.TextPart("Check."))
	_, result, err := runner.NewTurn(execCtx, task)
	require.ErrorIs(t, err, store.lost)
	assert.Nil(t, result)
	require.Greater(t, len(store.batches), 1)
	entries := store.view.History.Entries
	require.NotEmpty(t, entries)
	assert.Equal(t, []*gent.MessageContent{{Role: gent.ChatMessageTypeHuman,
		Parts: []gent.ContentPart{gent.TextPart(reminder)}}}, entries[len(entries)-1].Messages)
	_, err = store.codecs.MarshalRunViewDisplay(store.view)
	require.NoError(t, err)
	for _, start := range []int{0, 1} {
		fresh := NewLoop(gent.DefaultModelId, output.NewTextOutput()).
			WithReminderWrapper(func(string) string {
				t.Error("the accepted reminder was rendered again")
				return "Replacement"
			})
		codecs, err := gent.NewConfiguredCodecRegistry(fresh)
		require.NoError(t, err)
		state := gent.NewRunState(execCtx.RunId())
		if start > 0 {
			loaded, err := codecs.UnmarshalRunState(store.first)
			require.NoError(t, err)
			require.Equal(t, gent.RunStateReady, loaded.Status)
			state = loaded.State
		}
		for _, batch := range store.batches[start:] {
			applied, err := state.Apply(batch, codecs)
			require.NoError(t, err)
			require.Equal(t, gent.ApplyApplied, applied.Status)
		}
		next := newMockModel(nativeTestResponse(answerChoice("Done.")))
		worker := executor.NewRunner(fresh, &gent.Config{Codecs: codecs, Runtime: tt.Runtime(next)})
		restored, err := worker.Restore(t.Context(), state)
		require.NoError(t, err)
		require.Equal(t, gent.RestoreReady, restored.Status)
		answer, _, err := worker.Continue(restored.Context)
		restored.Context.Release()
		require.NoError(t, err)
		assert.Equal(t, "Done.", answer)
		assert.Equal(t, [][]*gent.ModelMessage{{task.Messages[0],
			gent.TextParts(gent.ChatMessageTypeHuman, reminder)}}, next.capturedMessages)
	}
}
