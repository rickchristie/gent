package genttest_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/output"
	"github.com/rickchristie/gent/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type privateNotes struct {
	Notes       []string
	TurnUpdates int
}

// The application contract and its JSON codec have separate versions. Reuse the same
// buffer on writes and keep the reader's buffer to test ownership at both boundaries.
type noteMemory struct {
	privateNotes
	buffer json.RawMessage
}

func (*noteMemory) CheckpointType() string { return "test.notes" }
func (*noteMemory) CheckpointVersion() int { return 3 }
func (m *noteMemory) ResetTurn()           { m.TurnUpdates = 0 }

func (m *noteMemory) SaveCheckpointState() (*gent.EncodedValue, error) {
	body, err := json.Marshal(m.privateNotes)
	if err != nil {
		return nil, err
	}
	m.buffer = append(m.buffer[:0], body...)
	return &gent.EncodedValue{Type: "notes.json", Version: 7, Data: m.buffer}, nil
}

func (m *noteMemory) RestoreCheckpointState(value *gent.EncodedValue) error {
	if value.Type != "notes.json" || value.Version != 7 {
		return fmt.Errorf("wrong note encoding %s v%d", value.Type, value.Version)
	}
	m.buffer = value.Data
	return json.Unmarshal(value.Data, &m.privateNotes)
}

func newNotes() gent.LoopData { return &noteMemory{} }

func noteRegistry(t *testing.T) *gent.CodecRegistry {
	t.Helper()
	codecs, err := gent.NewConfiguredCodecRegistry(react.Codecs(), gent.LoopDataCodec(newNotes))
	require.NoError(t, err)
	return codecs
}

func queuedNotes(t *testing.T, notes privateNotes) *gent.Task {
	t.Helper()
	data := &noteMemory{privateNotes: notes}
	task := gent.NewTask(gent.TextPart("Review."))
	require.NoError(t, task.SetInitialLoopData(data))
	clear(data.buffer)
	writer := noteRegistry(t)
	owned, err := writer.PrepareTask(t.Context(), task, nil)
	require.NoError(t, err)
	clear(task.InitialLoopData.Value.Data)
	document, err := writer.Marshal(owned)
	require.NoError(t, err)
	var loaded gent.Task
	require.NoError(t, noteRegistry(t).Unmarshal(document, &loaded))
	assert.Equal(t, owned, &loaded)
	return &loaded
}

type addNote struct {
	Text string `json:"text"`
}

func writeNote(_ context.Context, data gent.LoopData, input addNote) (
	*gent.ToolExecutionResponse, error,
) {
	m := data.(*noteMemory)
	m.Notes = append(m.Notes, input.Text)
	m.TurnUpdates++
	return &gent.ToolExecutionResponse{Status: gent.ToolExecuted, Instructions: "Saved."}, nil
}

func noteCatalog(t *testing.T) gent.ToolChain {
	t.Helper()
	catalog := toolchain.NewCatalog()
	spec := gent.DefineToolSpec[addNote]("remember").MustBuild()
	err := toolchain.RegisterTool(catalog, spec, func(
		ctx context.Context, data gent.LoopData, in addNote, config gent.BasicToolConfig,
	) (*gent.ToolExecutionResponse, error) {
		if config.Id != "remember" {
			return nil, errors.New("wrong catalog binding")
		}
		return writeNote(ctx, data, in)
	})
	require.NoError(t, err)
	settings, err := catalog.Encode([]gent.ToolConfig{gent.BasicToolConfig{Id: "remember"}})
	require.NoError(t, err)
	chain, err := catalog.Build(settings)
	require.NoError(t, err)
	return chain
}

type noteRecorder struct {
	*testStore
	outcomes []*gent.StoredOutcome
	latest   *gent.StoredSnapshot
}

func (s *noteRecorder) Save(_ context.Context, batch *gent.SaveBatch,
	capture func() (*gent.RunState, error),
) error {
	save, err := s.codecs.PrepareSave(batch, capture, 1)
	if err != nil {
		return err
	}
	s.rows = append(s.rows, save.Batch)
	s.latest = save.Snapshot
	if len(s.rows) == 1 {
		s.snapshot = save.Snapshot.Document
	}
	if save.Outcome != nil {
		s.outcomes = append(s.outcomes, save.Outcome)
	}
	return nil
}

func newNoteWorker(t *testing.T, store *noteRecorder, limit bool) (
	executor.RecordedRunner, *genttest.Harness,
) {
	t.Helper()
	schema, err := output.NewJsonOutput[policyDecision]()
	require.NoError(t, err)
	doc, err := schema.MarshalSchema()
	require.NoError(t, err)
	processor, err := output.NewDynamicOutput(doc)
	require.NoError(t, err)
	h := genttest.NewHarness(t, genttest.Script{
		genttest.ToolCall{Name: "remember", Arguments: `{"text":"first"}`},
		genttest.ToolCall{Name: "remember", Arguments: `{"text":"second"}`},
		genttest.Answer{Text: `{"id":9007199254740993}`},
	})
	chain := noteCatalog(t)
	store.codecs = noteRegistry(t)
	require.NoError(t, chain.RegisterCodecs(store.codecs))
	cfg := &gent.Config{Runtime: h.Runtime(), Recorder: store, Codecs: store.codecs, ToolChain: chain}
	if limit {
		cfg.Limits = []gent.Limit{{Type: gent.LimitExactKey, Key: gent.SCIterations, MaxValue: 1}}
	}
	return executor.NewRunner(react.NewLoop(gent.DefaultModelId, processor), cfg).Recorded(), h
}

func checkNotes(t *testing.T, stored *gent.StoredOutcome, want privateNotes) *gent.Outcome {
	t.Helper()
	// A reader of the standalone document needs only the answer codec and its destination.
	opened, err := gent.NewCodecRegistry().OpenOutcome(stored.Document)
	require.NoError(t, err)
	for range 2 {
		dst := new(noteMemory)
		require.NoError(t, opened.RestoreLoopData(dst))
		assert.Equal(t, want, dst.privateNotes)
		clear(dst.buffer)
		clear(dst.Notes)
	}
	return opened
}

func TestQueuedTaskPrivateMemory(t *testing.T) {
	type input struct{ path string }
	type expected struct{ start, paused, finished privateNotes }
	type testCase struct {
		in   input
		want expected
	}
	secret := strings.Repeat("private", 100)
	want := expected{privateNotes{[]string{secret}, 5}, privateNotes{[]string{secret, "first"}, 6},
		privateNotes{[]string{secret, "first", "second"}, 7}}
	for _, tc := range []testCase{
		{input{"all batches"}, want},
		{input{"snapshot and tail"}, want},
		{input{"latest snapshot"}, want},
	} {
		t.Run(tc.in.path, func(t *testing.T) {
			ctx := t.Context()
			task := queuedNotes(t, tc.want.start)
			store := &noteRecorder{testStore: new(testStore)}
			worker, h := newNoteWorker(t, store, true)
			pause, err := worker.Run(ctx, "private", task)
			require.NoError(t, err)
			require.Equal(t, gent.ExecutionPaused, pause.Status)
			require.Equal(t, gent.TerminationLimitExceeded, pause.TerminationReason)
			h.AssertModelCalls(t, gent.DefaultModelId, 1)
			assert.Equal(t, task.Messages, h.ModelRequests(gent.DefaultModelId)[0].Messages)
			require.Len(t, store.outcomes, 1)
			paused := store.outcomes[0]
			assert.Equal(t, pause, checkNotes(t, paused, tc.want.paused).Result)
			first := store.rows[0].Batch(t, store.codecs)
			require.Equal(t, gent.PhaseInitial, first.Checkpoint.Phase)
			root := first.Checkpoint.Contexts[0]
			assert.Equal(t, *task.InitialLoopData, root.Extensions["data"])
			original, err := store.codecs.Decode(root.Task)
			require.NoError(t, err)
			assert.Equal(t, gent.NewTask(gent.TextPart("Review.")), original)
			worker, h = newNoteWorker(t, store, false)
			var state *gent.RunState
			switch tc.in.path {
			case "all batches":
				state = fullState(t, store.testStore)
			case "snapshot and tail":
				state = loadWorkerState(t, store.testStore)
			case "latest snapshot":
				loaded, err := store.codecs.UnmarshalRunState(store.latest.Document)
				require.NoError(t, err)
				require.Equal(t, gent.RunStateReady, loaded.Status)
				state = loaded.State
			}
			result, err := worker.Resume(ctx, state)
			require.NoError(t, err)
			require.Equal(t, gent.ExecutionFinished, result.Status)
			assert.Equal(t, pause.TurnId, result.TurnId)
			h.AssertModelCalls(t, gent.DefaultModelId, 2)
			require.Len(t, store.outcomes, 2)
			final := checkNotes(t, store.outcomes[1], tc.want.finished)
			assert.Equal(t, result, final.Result)
			answer, err := output.DecodeAnswer[policyDecision](final)
			require.NoError(t, err)
			assert.Equal(t, policyDecision{Id: 9007199254740993}, answer)
			checkNotes(t, paused, tc.want.paused)
			accepted := genttest.FromStoredBatches(t, store.codecs, first.RunId, store.rows)
			// JSON preserves the instant. Go keeps its monotonic clock only in this process.
			wantOutcome := *store.outcomes[1]
			wantOutcome.CompletedAt = wantOutcome.CompletedAt.Round(0)
			assert.Equal(t, &wantOutcome, accepted.StoredOutcome(t))
			assert.Equal(t, final.Result, accepted.Outcome(t).Result)
			view := accepted.RunView(t)
			assert.Nil(t, view.Checkpoint.Outcome.LoopData)
			assert.Nil(t, view.Checkpoint.LastOutcome.LoopData)
		})
	}
}

// Check a real accepted tool boundary. At this point the new note and the advanced
// plan must either both be visible or both be absent.
func TestLoopDataToolCheckpoint(t *testing.T) {
	type input struct{ phase gent.ExecutionPhase }
	type expected struct {
		progress int
		notes    privateNotes
	}
	type testCase struct {
		in   input
		want expected
	}
	seed := privateNotes{[]string{"original"}, 9}
	store := &noteRecorder{testStore: new(testStore)}
	worker, h := newNoteWorker(t, store, true)
	result, err := worker.Run(t.Context(), "notes", queuedNotes(t, seed))
	require.NoError(t, err)
	require.Equal(t, gent.ExecutionPaused, result.Status)
	h.AssertToolCalls(t, "remember")
	id := store.rows[0].Batch(t, store.codecs).RunId
	for _, tc := range []testCase{
		{input{gent.PhaseToolReady}, expected{0, seed}},
		{input{gent.PhaseToolCompleted}, expected{1, privateNotes{[]string{"original", "first"}, 10}}},
	} {
		t.Run(string(tc.in.phase), func(t *testing.T) {
			view := gent.NewRunView(id)
			for _, row := range store.rows {
				applied, err := view.ApplyStoredBatch(row.Document, &row.Receipt, store.codecs)
				require.NoError(t, err)
				require.Equal(t, gent.ApplyApplied, applied.Status)
				if view.Checkpoint.Phase != tc.in.phase {
					continue
				}
				root := view.Checkpoint.Contexts[0]
				value, err := store.codecs.Decode(root.State["gent:tool_plan"])
				require.NoError(t, err)
				plan := value.(*gent.ToolPlan)
				assert.Equal(t, tc.want.progress, plan.NextCall)
				assert.Len(t, plan.Results, tc.want.progress)
				data := root.Extensions["data"]
				memory := new(noteMemory)
				require.NoError(t, memory.RestoreCheckpointState(&data.Value))
				assert.Equal(t, tc.want.notes, memory.privateNotes)
				return
			}
			t.Fatalf("no %s checkpoint", tc.in.phase)
		})
	}
}

func TestLoopDataNewTurn(t *testing.T) {
	seed := privateNotes{[]string{"start"}, 8}
	task := queuedNotes(t, seed)
	store := &noteRecorder{testStore: &testStore{codecs: noteRegistry(t)}}
	h := genttest.NewHarness(t, genttest.Script{
		genttest.ToolCall{Name: "remember", Arguments: `{"text":"one"}`},
		genttest.Answer{Text: "One."},
		genttest.ToolCall{Name: "remember", Arguments: `{"text":"two"}`},
		genttest.Answer{Text: "Two."},
	})
	var calls []gent.LoopData
	chain := toolchain.New()
	tool := gent.DefineTool("remember", func(
		ctx context.Context, data gent.LoopData, in addNote,
	) (*gent.ToolExecutionResponse, error) {
		calls = append(calls, data)
		return writeNote(ctx, data, in)
	}).MustBuild()
	chain.RegisterTool(tool)
	runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
		&gent.Config{Runtime: h.Runtime(), ToolChain: chain, Codecs: store.codecs, Recorder: store})
	execCtx, err := runner.NewExecutionContext(t.Context(), "two turns")
	require.NoError(t, err)
	defer execCtx.Release()
	first, _, err := runner.NewTurn(execCtx, task)
	require.NoError(t, err)
	assert.Equal(t, "One.", first)
	require.Len(t, calls, 1)
	assert.Same(t, execCtx.Data(), calls[0])
	before := len(store.rows)
	empty, failed, err := runner.NewTurn(execCtx, task)
	assert.EqualError(t, err, "gent: initial LoopData requires a new run")
	assert.Empty(t, empty)
	assert.Nil(t, failed)
	assert.Len(t, store.rows, before)
	memory := execCtx.Data().(*noteMemory)
	assert.Equal(t, privateNotes{[]string{"start", "one"}, 9}, memory.privateNotes)
	second, _, err := runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Next.")))
	require.NoError(t, err)
	assert.Equal(t, "Two.", second)
	require.Len(t, calls, 2)
	assert.Same(t, execCtx.Data(), calls[1])
	require.Len(t, store.outcomes, 2)
	early := checkNotes(t, store.outcomes[0], privateNotes{[]string{"start", "one"}, 9})
	text, err := early.Text()
	require.NoError(t, err)
	assert.Equal(t, first, text)
	checkNotes(t, store.outcomes[1], privateNotes{[]string{"start", "one", "two"}, 1})
	h.AssertAllResponsesUsed(t)
}

func TestLoopDataConcurrentRuns(t *testing.T) {
	type key struct{}
	type observation struct {
		id       gent.ToolIdentity
		data     *noteMemory
		label    string
		deadline time.Time
	}
	type result struct {
		value string
		err   error
	}
	started := make(chan observation, 2)
	both := make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	handler := func(ctx context.Context, data gent.LoopData, in addNote) (
		*gent.ToolExecutionResponse, error,
	) {
		id, _ := gent.ToolIdentityFromContext(ctx)
		deadline, _ := ctx.Deadline()
		label := ctx.Value(key{}).(string)
		started <- observation{id, data.(*noteMemory), label, deadline}
		select {
		case <-both:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		in.Text += label
		return writeNote(ctx, data, in)
	}
	chain := toolchain.New()
	chain.RegisterTool(gent.DefineTool("remember", handler).MustBuild())
	h := genttest.NewHarness(t, genttest.Script{
		genttest.ToolCall{Name: "remember", Arguments: `{"text":"seen-"}`},
		genttest.Answer{Text: "Done."},
	})
	task := queuedNotes(t, privateNotes{[]string{"shared input"}, 1})
	runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
		&gent.Config{Runtime: h.Runtime(), ToolChain: chain, Codecs: noteRegistry(t)})
	results := make(chan result, 2)
	for _, name := range []string{"a", "b"} {
		go func() {
			value, _, err := runner.Run(context.WithValue(ctx, key{}, name), name, task)
			results <- result{value, err}
		}()
	}
	var got []observation
	for range 2 {
		select {
		case call := <-started:
			got = append(got, call)
		case r := <-results:
			t.Fatalf("worker exited before the two calls overlapped: %v", r)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	close(both)
	for range 2 {
		assert.Equal(t, result{"Done.", nil}, <-results)
	}
	deadline, _ := ctx.Deadline()
	assert.NotSame(t, got[0].data, got[1].data)
	assert.NotEqual(t, got[0].id.RunId, got[1].id.RunId)
	assert.NotEqual(t, got[0].label, got[1].label)
	for _, call := range got {
		assert.Equal(t, deadline, call.deadline)
		want := privateNotes{[]string{"shared input", "seen-" + call.label}, 2}
		assert.Equal(t, want, call.data.privateNotes)
	}
}

func TestCallToolLoopData(t *testing.T) {
	data := &noteMemory{privateNotes: privateNotes{[]string{"keep"}, 10}}
	chain := noteCatalog(t)
	reply := genttest.CallTool(t, chain, genttest.ToolCall{
		Name: "remember", Arguments: `{"text":"next"}`,
	}, data)
	assert.Equal(t, privateNotes{[]string{"keep", "next"}, 1}, data.privateNotes)
	status, ok := reply.ExecutionStatus()
	assert.True(t, ok)
	assert.Equal(t, gent.ToolExecuted, status)
}
