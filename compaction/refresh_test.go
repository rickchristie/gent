package compaction_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/compaction"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/output"
	"github.com/rickchristie/gent/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const memoryKey = "policy:memory"

func human(text string) *gent.ModelMessage {
	return gent.TextParts(gent.ChatMessageTypeHuman, text)
}

func contextBlock(key string, version int, body string) string {
	const format = `<context key="%s" version="%d">%s</context>`
	return fmt.Sprintf(format, key, version, body)
}

func memoryTask() *gent.Task {
	return &gent.Task{
		Instructions: []*gent.ModelMessage{gent.TextParts(gent.ChatMessageTypeSystem, "Rules.")},
		Messages: []*gent.ModelMessage{human("Ask."), human("A0").WithContextKey(memoryKey),
			human("Also."), human("Same").WithContextKey("static")},
	}
}

func TestTaskKeys(t *testing.T) {
	type input struct{ messages, prefix []*gent.ModelMessage }
	type expected struct{ err string }
	type row struct {
		name string
		in   input
		want expected
	}
	a, b := human("a").WithContextKey("k"), human("b")
	for _, tc := range []row{
		{"context first", input{[]*gent.ModelMessage{a, b}, nil}, expected{}},
		{"context last", input{[]*gent.ModelMessage{b, a}, nil}, expected{}},
		{"context only", input{[]*gent.ModelMessage{a}, nil},
			expected{"Task.Messages must contain at least one user message"}},
		{"duplicate", input{[]*gent.ModelMessage{a, b, a}, nil},
			expected{`Messages[2]: duplicate context key "k"`}},
		{"blank", input{[]*gent.ModelMessage{human(" ").WithContextKey("k"), b}, nil},
			expected{`Messages[0] key "k": gent: empty application text`}},
		{"key", input{[]*gent.ModelMessage{b, human("a").WithContextKey(" ")}, nil},
			expected{`Messages[1] key " ": gent: context key must be nonblank UTF-8`}},
		{"bad encoding", input{[]*gent.ModelMessage{human("\xff").WithContextKey("k"), b}, nil},
			expected{`Messages[0] key "k": gent: application text is not valid UTF-8`}},
		{"file", input{[]*gent.ModelMessage{b, {Role: gent.ChatMessageTypeHuman, ContextKey: "k",
			Parts: []gent.ContentPart{gent.PDFPart([]byte("file"))}}}, nil},
			expected{`Messages[1] key "k": gent: application text required, got gent.BinaryContent`}},
		{"assistant", input{[]*gent.ModelMessage{
			gent.TextParts(gent.ChatMessageTypeAI, "a").WithContextKey("k"), b}, nil},
			expected{`Messages[0] key "k": gent: context requires a human message without native items`}},
		{"system", input{[]*gent.ModelMessage{b}, []*gent.ModelMessage{
			gent.TextParts(gent.ChatMessageTypeSystem, "a").WithContextKey("k")}},
			expected{"Instructions[0] cannot have a context key"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := &gent.Task{Messages: tc.in.messages, Instructions: tc.in.prefix}
			err := gent.ValidateTask(task)
			if tc.want.err != "" {
				assert.EqualError(t, err, tc.want.err)
				return
			}
			require.NoError(t, err)
			registry := gent.NewCodecRegistry()
			document, err := registry.Marshal(task)
			require.NoError(t, err)
			var decoded gent.Task
			require.NoError(t, registry.Unmarshal(document, &decoded))
			assert.Equal(t, task, &decoded)
		})
	}
	assert.PanicsWithValue(t, "gent: empty context key", func() { human("a").WithContextKey("") })
}

type progress struct {
	codecs *gent.CodecRegistry
	n      int
}

func (*progress) CheckpointType() string { return "test:compaction" }
func (*progress) CheckpointVersion() int { return 1 }
func (*progress) ResetTurn()             {}
func (p *progress) SaveCheckpointState() (*gent.EncodedValue, error) {
	v, err := p.codecs.Encode(p.n)
	return &v, err
}
func (p *progress) RestoreCheckpointState(saved *gent.EncodedValue) error {
	n, err := p.codecs.Decode(*saved)
	if err == nil {
		p.n = n.(int)
	}
	return err
}

type render struct {
	key, current                         string
	progress, limit, iteration, previous int
}

type renders struct {
	calls []render
	info  []*gent.CompactionInfo
	fail  error
}

func (r *renders) refresh(ctx context.Context, in *gent.ContextRefreshInput) (
	*gent.ContextRefreshResult, error,
) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	n := in.Data.(*progress).n
	r.calls = append(r.calls, render{in.Key, in.CurrentText, n, in.MaxBytes, in.Info.Iteration,
		in.Info.Stats.GetCounter(gent.SCCompactions)})
	r.info = append(r.info, in.Info)
	if r.fail != nil {
		return nil, r.fail
	}
	parts := []gent.ContentPart{gent.TextPart(in.CurrentText)}
	if in.Key == memoryKey {
		parts = []gent.ContentPart{gent.TextPart("A"), gent.TextPart(fmt.Sprint(n))}
	}
	return &gent.ContextRefreshResult{Parts: parts}, nil
}

func refreshWorker(t *testing.T, r *renders, override ...gent.CompactionStrategy) *worker {
	t.Helper()
	return runRefreshScript(t, r, refreshScript(t), override...)
}

func refreshScript(t *testing.T) *genttest.Harness {
	t.Helper()
	h := genttest.NewHarness(t, genttest.Script{genttest.ToolCall{Name: "advance"},
		genttest.ToolCall{Name: "advance"}, genttest.Answer{Text: "Done."}})
	h.ForModel("summary").Respond(genttest.Answer{Text: "S1"}, genttest.Answer{Text: "S2"})
	return h
}

func runRefreshScript(
	t *testing.T, r *renders, h *genttest.Harness, override ...gent.CompactionStrategy,
) *worker {
	t.Helper()
	chain := toolchain.New().RegisterTool(gent.DefineTool("advance", func(
		ctx context.Context, data gent.LoopData, _ struct{},
	) (*gent.ToolExecutionResponse, error) {
		data.(*progress).n++
		return &gent.ToolExecutionResponse{Status: gent.ToolExecuted, Instructions: "Next."}, nil
	}).MustBuild())
	codecs := gent.NewCodecRegistry()
	require.NoError(t, chain.RegisterCodecs(codecs))
	require.NoError(t, gent.LoopDataCodec(func() gent.LoopData {
		return &progress{codecs: codecs}
	}).RegisterCodecs(codecs))
	db := &store{registry: codecs}
	strategy := compaction.NewSummarization("summary").
		WithUserMessageRetention(&gent.RetentionPolicy{MaxBytes: 1, Marker: "!"}).
		WithContextRefresh("absent", r.refresh).
		WithContextRefresh("static", r.refresh).
		WithContextRefresh(memoryKey, r.refresh, 2).
		WithPrompt("Brief.")
	var policy gent.CompactionStrategy = strategy
	if len(override) > 0 {
		policy = override[0]
	}
	runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
		&gent.Config{
			Runtime: h.Runtime(), ToolChain: chain, Codecs: codecs, Recorder: db, CompactionStrategy: policy,
			CompactionTrigger: compaction.NewStatThresholdTrigger().OnCounter(gent.SCIterations, 1),
		})
	return &worker{db: db, h: h, runner: runner}
}

func startRefresh(t *testing.T, w *worker) (string, *gent.ExecutionResult, error) {
	t.Helper()
	task := memoryTask()
	require.NoError(t, task.SetInitialLoopData(&progress{codecs: w.db.registry}))
	return w.runner.Run(t.Context(), "memory", task)
}

func verifyRefresh(t *testing.T) {
	t.Helper()
	r := &renders{}
	w := refreshWorker(t, r)
	answer, result, err := startRefresh(t, w)
	require.NoError(t, err)
	require.Equal(t, "Done.", answer)
	w.h.AssertAllResponsesUsed(t)
	want := []render{
		{memoryKey, "A0", 1, 2, 1, 0}, {"static", "Same", 1, 0, 1, 0},
		{memoryKey, "A1", 2, 2, 2, 1}, {"static", "Same", 2, 0, 2, 1},
	}
	require.Equal(t, want, r.calls)
	db := w.db
	id := db.rows[0].Batch(t, db.registry).RunId
	for i := range 2 {
		info := r.info[i*2]
		assert.Same(t, info, r.info[i*2+1])
		assert.Equal(t, id, info.RunId)
		assert.Equal(t, result.TurnId, info.TurnId)
		assert.Equal(t, i, info.Stats.GetTurnCounter(gent.SCCompactions))
	}
	requests := w.h.ModelRequests(gent.DefaultModelId)
	require.Len(t, requests, 3)
	for i, request := range requests {
		wantMessages := []*gent.ModelMessage{gent.TextParts(gent.ChatMessageTypeSystem, "Rules."),
			human("Ask."), human(contextBlock(memoryKey, i+1, fmt.Sprint("A", i))), human("Also."),
			human(contextBlock("static", 1, "Same"))}
		if i > 0 {
			wantMessages = append(wantMessages, human(summaryText(i)))
		}
		assert.Equal(t, wantMessages, request.Messages)
	}
	// With no recent window the completed exchange follows the exact main prefix.
	summaries := w.h.ModelRequests("summary")
	require.Len(t, summaries, 2)
	for i, summary := range summaries {
		prefix := requests[i].Messages
		require.Len(t, summary.Messages, len(prefix)+3)
		assert.Equal(t, prefix, summary.Messages[:len(prefix)])
		call := label(id, i+1)
		assert.Equal(t, []string{"ai " + call + " advance {}", "tool " + call + " advance Next.",
			"human Brief."}, summaryTrace(summaries[i : i+1])[0][len(prefix):])
	}
	view := genttest.FromStoredBatches(t, db.registry, id, db.rows).RunView(t)
	var versions []string
	var source gent.EntryId
	var static int
	for _, e := range view.History.Entries {
		for _, m := range e.Messages {
			text := gent.ContentText(m.Parts)
			switch text {
			case "A0", "A1", "A2":
				assert.Equal(t, gent.RecordSystemInjected, e.Origin)
				if source != "" {
					assert.Equal(t, []gent.EntryId{source}, e.Replaces)
				}
				source = e.Id
				versions = append(versions, text)
			case "Same":
				static++
			}
		}
	}
	assert.Equal(t, []string{"A0", "A1", "A2"}, versions)
	assert.Equal(t, 1, static)
	for i, index := range db.compacted {
		for _, start := range []int{0, index - 1, index} {
			next := &renders{}
			fresh := refreshWorker(t, next)
			state := load(t, fresh, db, index, start)
			restored, err := fresh.runner.Restore(t.Context(), state)
			require.NoError(t, err)
			require.Equal(t, gent.RestoreReady, restored.Status)
			execCtx := restored.Context
			task, err := execCtx.Task()
			require.NoError(t, err)
			assert.Equal(t, memoryTask().Messages, task.Messages)
			answer, _, err := fresh.runner.Continue(execCtx)
			execCtx.Release()
			require.NoError(t, err)
			assert.Equal(t, "Done.", answer)
			fresh.h.AssertAllResponsesUsed(t)
			assert.True(t, slices.Equal(want[(i+1)*2:], next.calls))
			assert.Equal(t, requestText(requests[i+1:]),
				requestText(fresh.h.ModelRequests(gent.DefaultModelId)))
			assert.Equal(t, requestText(w.h.ModelRequests("summary")[i+1:]),
				requestText(fresh.h.ModelRequests("summary")))
		}
	}
}

func TestRefreshAndRestore(t *testing.T) {
	verifyRefresh(t)
}

func TestRejectedRefresh(t *testing.T) {
	r := &renders{fail: errors.New("render failed")}
	w := refreshWorker(t, r)
	answer, result, err := startRefresh(t, w)
	require.ErrorIs(t, err, r.fail)
	assert.Nil(t, result)
	assert.Empty(t, answer)
	assert.Empty(t, w.db.compacted)
	assert.Empty(t, w.h.ModelRequests("summary"))
	require.Len(t, r.calls, 1)
	for _, start := range []int{0, len(w.db.rows)} {
		next := &renders{}
		fresh := refreshWorker(t, next)
		answer, _, err = fresh.runner.Resume(t.Context(), load(t, fresh, w.db, len(w.db.rows), start))
		require.NoError(t, err)
		assert.Equal(t, "Done.", answer)
		assert.Equal(t, r.calls, next.calls[:1])
		assert.Len(t, next.calls, 4)
		fresh.h.AssertAllResponsesUsed(t)
	}
}

// Reuse one configuration across independent runs. The ordered key bindings are read-only.
func TestConcurrentStrategies(t *testing.T) {
	refresh := func(
		_ context.Context, in *gent.ContextRefreshInput,
	) (*gent.ContextRefreshResult, error) {
		return &gent.ContextRefreshResult{Parts: []gent.ContentPart{gent.TextPart(in.CurrentText)}}, nil
	}
	strategy := compaction.NewSummarization("summary").
		WithContextRefresh(memoryKey, refresh).WithContextRefresh("static", refresh)
	assert.PanicsWithValue(t, `gent: duplicate context key "static"`, func() {
		strategy.WithContextRefresh("static", refresh)
	})
	var wg sync.WaitGroup
	for i := range 4 {
		w := refreshWorker(t, &renders{}, strategy)
		task := memoryTask()
		require.NoError(t, task.SetInitialLoopData(&progress{codecs: w.db.registry}))
		task.Messages[1] = human(fmt.Sprint(i)).WithContextKey(memoryKey)
		wg.Add(1)
		go func() {
			defer wg.Done()
			answer, _, err := w.runner.Run(t.Context(), "parallel", task)
			assert.NoError(t, err)
			assert.Equal(t, "Done.", answer)
			if err == nil {
				assert.Equal(t, contextBlock(memoryKey, 1, fmt.Sprint(i)), gent.ContentText(
					w.h.ModelRequests(gent.DefaultModelId)[2].Messages[2].Parts))
			}
		}()
	}
	wg.Wait()
}
