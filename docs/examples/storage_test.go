package examples

import (
	"context"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/compaction"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type pauseLoop struct{}

type firstCaptureStore struct {
	*MemoryStore
	first  *gent.StoredSnapshot
	phases []gent.ExecutionPhase
}

func (store *firstCaptureStore) Commit(ctx context.Context, batch *gent.SaveBatch,
	save *gent.PreparedSave,
) error {
	if err := store.MemoryStore.Commit(ctx, batch, save); err != nil {
		return err
	}
	if save.Snapshot != nil {
		store.phases = append(store.phases, batch.Checkpoint.Phase)
		if store.first == nil {
			store.first = save.Snapshot
		}
	}
	return nil
}

type stopAtCompaction struct {
	LengthTrigger
	returnCancellation bool
}

func (trigger *stopAtCompaction) NotifyCompacted(execCtx *gent.ExecutionContext) error {
	execCtx.Stop()
	if trigger.returnCancellation {
		return execCtx.Context().Err()
	}
	return nil
}

func TestRecorderCapturesCompaction(t *testing.T) {
	type input struct{ trigger gent.CompactionTrigger }
	type expected struct {
		answer   string
		status   gent.ExecutionStatus
		captures []gent.ExecutionPhase
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, test := range []testCase{
		{"completed", input{&LengthTrigger{}}, expected{"Ready.", gent.ExecutionFinished,
			[]gent.ExecutionPhase{gent.PhaseCompactionCompleted}}},
		{"completed before pause", input{&stopAtCompaction{}}, expected{"", gent.ExecutionPaused,
			[]gent.ExecutionPhase{gent.PhaseCompactionCompleted}}},
		{"event in pause batch", input{&stopAtCompaction{returnCancellation: true}},
			expected{"", gent.ExecutionPaused, []gent.ExecutionPhase{gent.PhasePaused}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			codecs := gent.NewCodecRegistry()
			store := &firstCaptureStore{MemoryStore: NewMemoryStore()}
			runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
				&gent.Config{
					Runtime: gent.NewRuntime(gent.ModelRegistry{gent.DefaultModelId: &FixedModel{Text: "Ready."}}),
					Codecs:  codecs, Recorder: &BatchRecorder{Codecs: codecs, Store: store},
					CompactionTrigger: test.input.trigger, CompactionStrategy: compaction.NewSlidingWindow(1),
				})
			execCtx, err := runner.NewExecutionContext(context.Background(), "capture at compaction")
			require.NoError(t, err)
			defer execCtx.Release()
			value, result, err := runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Work.")))
			require.NoError(t, err)
			assert.Equal(t, test.expected.answer, value)
			assert.Equal(t, test.expected.status, result.Status)
			require.Equal(t, test.expected.captures, store.phases)

			saved := store.Read(execCtx.RunId())
			require.NotNil(t, saved.Outcome)
			opened, err := codecs.OpenOutcome(saved.Outcome.Document)
			require.NoError(t, err)
			assert.Equal(t, result, opened.Result)
			assert.Equal(t, saved.Head, saved.OutcomeEventNumber)
			full, err := replayBatches(t.Context(), execCtx.RunId(), saved, codecs)
			require.NoError(t, err)
			loaded, err := codecs.UnmarshalRunState(saved.Snapshot.Document)
			require.NoError(t, err)
			require.Equal(t, gent.RunStateReady, loaded.Status)
			var replayedCaptures []gent.ExecutionPhase
			for _, row := range saved.Batches {
				var batch gent.SaveBatch
				require.NoError(t, codecs.Unmarshal(row.Document, &batch))
				if batch.ShouldCaptureRunStateSnapshot(0) {
					replayedCaptures = append(replayedCaptures, batch.Checkpoint.Phase)
				}
				if batch.PreviousEventSequenceNumber < loaded.State.LastAppliedEventSequenceNumber() {
					continue
				}
				applied, err := loaded.State.Apply(&batch, codecs)
				require.NoError(t, err)
				require.Equal(t, gent.ApplyApplied, applied.Status)
			}
			assert.Equal(t, test.expected.captures, replayedCaptures)
			assert.Equal(t, full, loaded.State)
		})
	}
}

func (*pauseLoop) Output() gent.Output[string] { return output.NewTextOutput() }

func (*pauseLoop) Next(execCtx *gent.ExecutionContext) (*gent.AgentLoopResult, error) {
	data := execCtx.Data().(*LoopData)
	if data.TurnFiles == 0 {
		recordFile(execCtx)
		if err := appendHistory(execCtx); err != nil {
			return nil, err
		}
		stopAttempt(execCtx)
		return &gent.AgentLoopResult{Action: gent.LAContinue}, nil
	}
	return (&LocalLoop{}).Next(execCtx)
}

func TestReplayExamples(t *testing.T) {
	type input struct{ capture bool }
	type expected struct {
		pause    gent.ExecutionStatus
		answer   string
		progress Progress
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	cases := []testCase{
		{"batches", input{false}, expected{gent.ExecutionPaused, "Ready.", Progress{1, 1}}},
		{"capture and tail", input{true}, expected{gent.ExecutionPaused, "Ready.", Progress{1, 1}}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			config, err := loopDataConfig()
			if !assert.NoError(t, err) {
				return
			}
			store := NewMemoryStore()
			base := BatchRecorder{Codecs: config.Codecs, Store: store}
			captures := &firstCaptureStore{MemoryStore: store}
			config.Recorder = &base
			if test.input.capture {
				config.Recorder = &BatchRecorder{Codecs: config.Codecs, Store: captures, Every: 1}
			}
			accepted := &EventLog{}
			config.Subscribers = []*gent.SubscriberRegistration{{Subscriber: accepted}}
			loop := &pauseLoop{}
			// docs:start loop-data-runner
			runner := executor.NewRunner(loop, config)
			// Use the configured factory when creating a context or restoring accepted state.
			// docs:end loop-data-runner
			execCtx, err := runner.NewExecutionContext(context.Background(), "saved")
			if !assert.NoError(t, err) {
				return
			}
			defer execCtx.Release()
			task := gent.NewTask(gent.TextPart("Check files."))
			answer, result, err := runner.NewTurn(execCtx, task)
			assert.NoError(t, err)
			assert.Equal(t, "", answer)
			assert.Equal(t, test.expected.pause, result.Status)
			originalTurn := execCtx.TurnId()
			saved := store.Read(execCtx.RunId())
			full, err := replayBatches(t.Context(), execCtx.RunId(), saved, config.Codecs)
			if !assert.NoError(t, err) {
				return
			}
			view, err := replayArchive(t.Context(), execCtx.RunId(), saved, config.Codecs)
			assert.NoError(t, err)
			assert.Equal(t, saved.Head, view.LastAppliedEventSequenceNumber)
			assert.Equal(t, view.Activity, accepted.Events)
			// Even valid rows cannot prove that a page contained the last accepted batch.
			short := saved
			last := saved.Batches[len(saved.Batches)-1]
			short.Batches = saved.Batches[:len(saved.Batches)-1]
			partial, err := replayArchive(t.Context(), execCtx.RunId(), short, config.Codecs)
			assert.ErrorIs(t, err, gent.ErrArchiveIncomplete)
			assert.EqualError(t, err, fmt.Sprintf("%s: run %q reached event %d, expected %d",
				gent.ErrArchiveIncomplete, execCtx.RunId(), last.Receipt.FirstEventSequenceNumber-1,
				saved.Head))
			assert.Nil(t, partial)
			response := httptest.NewRecorder()
			require.NoError(t, writeRunDisplay(response, config.Codecs, view))
			display, err := config.Codecs.MarshalRunViewDisplay(view)
			require.NoError(t, err)
			assert.Equal(t, display, response.Body.Bytes())
			assert.Equal(t, "application/json", response.Header().Get("Content-Type"))
			before, err := config.Codecs.MarshalRunState(full)
			assert.NoError(t, err)
			state := full
			if test.input.capture {
				require.NotNil(t, captures.first)
				require.Less(t, captures.first.EventNumber, saved.Head)
				saved.Snapshot = captures.first
				state, err = loadRunState(t.Context(), execCtx.RunId(), saved, config.Codecs)
				assert.NoError(t, err)
				after, err := config.Codecs.MarshalRunState(state)
				assert.NoError(t, err)
				assert.Equal(t, before, after)
			}
			// The replacement owns fresh resources and the same accepted turn.
			execCtx.Release()
			restored, err := restoreContext(context.Background(), runner, state)
			if !assert.NoError(t, err) {
				return
			}
			defer restored.Release()
			assert.Equal(t, originalTurn, restored.TurnId())
			assert.Equal(t, test.expected.progress, restored.Data().(*LoopData).Progress)
			answer, result, err = continueTask(runner, restored)
			assert.NoError(t, err)
			assert.Equal(t, test.expected.answer, answer)
			assert.NoError(t, checkOutputResult(result))
			assert.Equal(t, test.expected.progress, restored.Data().(*LoopData).Progress)
			answer, result, err = continueTask(runner, restored)
			assert.NoError(t, err)
			assert.Equal(t, "", answer)
			assert.Equal(t, gent.ExecutionNoActiveTurn, result.Status)
			nextTask := gent.NewTask(gent.TextPart("Check more files."))
			_, result, err = runner.NewTurn(restored, nextTask)
			assert.NoError(t, err)
			assert.Equal(t, gent.ExecutionPaused, result.Status)
			assert.Equal(t, Progress{Files: 2, TurnFiles: 1}, restored.Data().(*LoopData).Progress)
			assert.NotEqual(t, originalTurn, restored.TurnId())
			// The exact retry is a no-op, including when its savepoint is old.
			var batch gent.SaveBatch
			assert.NoError(t, config.Codecs.Unmarshal(saved.Batches[0].Document, &batch))
			storedBefore := store.Read(execCtx.RunId())
			assert.NoError(t, base.Save(context.Background(), &batch, nil))
			// Retrying the first pause must not replace the second turn's outcome.
			require.NoError(t, config.Codecs.Unmarshal(last.Document, &batch))
			assert.NoError(t, base.Save(t.Context(), &batch, nil))
			assert.Equal(t, storedBefore, store.Read(execCtx.RunId()))
			seq, err := traceArchive(view)
			assert.NoError(t, err)
			seq.Close()
		})
	}
}

func TestCodecsAndInvalidReplay(t *testing.T) {
	codecs, err := codecExample()
	assert.NoError(t, err)
	data, err := codecs.Marshal(Answer{"Ready", 2})
	assert.NoError(t, err)
	var answer Answer
	assert.NoError(t, codecs.Unmarshal(data, &answer))
	assert.Equal(t, Answer{"Ready", 2}, answer)
	custom, err := registerCodec()
	assert.NoError(t, err)
	encoded, err := custom.Encode(Progress{3, 1})
	assert.NoError(t, err)
	decoded, err := custom.Decode(encoded)
	assert.NoError(t, err)
	assert.Equal(t, Progress{3, 1}, decoded)
	state := gent.NewRunState("")
	runner := executor.NewRunner(&LocalLoop{}, &gent.Config{Codecs: codecs})
	result, err := runner.Restore(context.Background(), state)
	assert.NoError(t, err)
	assert.Equal(t, gent.RestoreInvalid, result.Status)
	assert.Nil(t, result.Context)
}
