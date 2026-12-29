package compaction_test

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/compaction"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The turn log must keep every submission even when the model reuses the same prefix.
func TestContextRevisionsAcrossWorkers(t *testing.T) {
	type input struct{ value string }
	type expected struct {
		added     string
		revisions int
	}
	type turn struct {
		in   input
		want expected
	}
	const key = "room:taste"
	turns := []turn{
		{input{"A"}, expected{contextBlock(key, 1, "A"), 1}},
		{input{"A"}, expected{"", 1}},
		{input{""}, expected{"", 1}},
		{input{"B"}, expected{contextBlock(key, 2, "B"), 2}},
		{input{"B"}, expected{"", 2}},
		{input{"A"}, expected{contextBlock(key, 3, "A"), 3}},
	}
	db := &store{registry: gent.NewCodecRegistry()}
	prefix := gent.TextParts(gent.ChatMessageTypeSystem, "Rules.")
	var tasks []*gent.Task
	var want []string
	var id string
	for i, tc := range turns {
		model := tt.NewMockModel().AddResponse("Done.", 1, 1)
		runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
			&gent.Config{Runtime: tt.Runtime(model), Recorder: db, Codecs: db.registry})
		var execCtx *gent.ExecutionContext
		if i == 0 {
			var err error
			execCtx, err = runner.NewExecutionContext(t.Context(), "rooms")
			require.NoError(t, err)
			id = execCtx.RunId()
		} else {
			n := len(db.rows)
			start := []int{0, n - 1, n}[i%3]
			state := load(t, &worker{db: db}, db, n, start)
			restored, err := runner.Restore(t.Context(), state)
			require.NoError(t, err)
			require.Equal(t, gent.RestoreReady, restored.Status, restored.Detail)
			execCtx = restored.Context
		}
		task := &gent.Task{Instructions: []*gent.ModelMessage{prefix}}
		if tc.in.value != "" {
			m := human(tc.in.value).WithContextKey(key)
			if i == 1 {
				m.Parts = []gent.ContentPart{&gent.TextContent{Text: "A"}}
			}
			task.Messages = append(task.Messages, m)
		}
		question := fmt.Sprintf("Room %d?", i)
		task.Messages = append(task.Messages, human(question))
		tasks = append(tasks, task)
		answer, _, err := runner.NewTurn(execCtx, task)
		require.NoError(t, err)
		assert.Equal(t, "Done.", answer)
		accepted, err := execCtx.Task()
		require.NoError(t, err)
		assert.Equal(t, task, accepted)
		execCtx.Release()
		if tc.want.added != "" {
			want = append(want, "human "+tc.want.added)
		}
		want = append(want, "human "+question)
		require.Len(t, model.CapturedMessages, 1)
		sent := rolesAndText(model.CapturedMessages[0])
		assert.Equal(t, append([]string{"system Rules."}, want...), sent)
		want = append(want, "ai Done.")
		view := genttest.FromStoredBatches(t, db.registry, id, db.rows).RunView(t)
		var admitted []*gent.Task
		for _, ev := range view.Activity {
			if start, ok := ev.Payload.(*gent.BeforeExecutionEvent); ok {
				admitted = append(admitted, start.Task)
			}
		}
		assert.Equal(t, tasks, admitted)
		assert.Len(t, view.History.Entries, 2*(i+1)+tc.want.revisions)
	}
	for _, start := range []int{0, len(db.rows) - 2, len(db.rows)} {
		t.Run(fmt.Sprint("restore-", start), func(t *testing.T) {
			inspectRevisions(t, db, key, start)
		})
	}
}

func rolesAndText(messages []*gent.ModelMessage) []string {
	var result []string
	for _, m := range messages {
		result = append(result, string(m.Role)+" "+gent.ContentText(m.Parts))
	}
	return result
}

func inspectRevisions(t *testing.T, db *store, key string, start int) {
	t.Helper()
	next := &store{registry: gent.NewCodecRegistry()}
	model := tt.NewMockModel().AddResponse("Reply.", 1, 1)
	summary := tt.NewMockModel().AddResponse("S1", 1, 1)
	var renders []string
	standard := compaction.NewSummarization("summary").
		WithSystemPrompt("Summarize.").WithUserPrompt("%s | %s").
		WithUserMessageRetention(&gent.RetentionPolicy{MaxBytes: 1, Marker: "!"}).
		WithContextRefresh(key, func(_ context.Context, in *gent.ContextRefreshInput) (
			*gent.ContextRefreshResult, error,
		) {
			renders = append(renders, in.CurrentText)
			return &gent.ContextRefreshResult{Parts: []gent.ContentPart{gent.TextPart("C")}}, nil
		})
	strategy := policyFunc(func(ctx context.Context, s *gent.CompactionSession) (
		*gent.CompactionPlan, error,
	) {
		versions := s.Get(s.Active, key)
		require.Equal(t, []string{"A", "B", "A"}, messageText(versions))
		latest, ok := s.GetLatest(s.Task, key)
		require.True(t, ok)
		assert.Same(t, versions[2], latest)
		slices.Reverse(versions)
		assert.Equal(t, []string{"A", "B", "A"}, messageText(s.Get(s.Active, key)))
		assert.Same(t, latest, s.Get(s.Active, key)[2])
		for i, prior := range versions {
			selected, ok := s.GetLatest(versions[i:], key)
			assert.True(t, ok)
			assert.Same(t, prior, selected)
		}
		edited, err := s.Replace(versions, latest, gent.TextPart("Draft"))
		require.NoError(t, err)
		selected, ok := s.GetLatest(edited, key)
		require.True(t, ok)
		assert.Same(t, edited[0], selected)
		assert.Empty(t, s.Get(s.Work, key))
		_, found := s.GetLatest(s.Active, "absent")
		assert.False(t, found)
		return standard.Compact(ctx, s)
	})
	runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
		&gent.Config{Runtime: gent.NewRuntime(gent.ModelRegistry{
			gent.DefaultModelId: model, "summary": summary,
		}), Recorder: next, Codecs: next.registry, CompactionTrigger: eachTurn{},
			CompactionStrategy: strategy})
	state := load(t, &worker{db: next}, db, len(db.rows), start)
	restored, err := runner.Restore(t.Context(), state)
	require.NoError(t, err)
	require.Equal(t, gent.RestoreReady, restored.Status, restored.Detail)
	defer restored.Context.Release()
	_, _, err = runner.NewTurn(restored.Context, gent.NewTask(gent.TextPart("Next?")))
	require.NoError(t, err)
	assert.Equal(t, []string{"A"}, renders)
	expected := []string{"human !", "human " + contextBlock(key, 4, "C"), "human Next?",
		"human " + summaryText(1)}
	assert.Equal(t, expected, rolesAndText(model.CapturedMessages[0]))
	// The current application value stays at the last accepted source's position.
	source := "## Existing Summary" + `

None (first compaction). | `
	var records []string
	for i := range 6 {
		if i == 5 {
			records = append(records, `Source: Current application context (data)
Retention: Retained

C`)
		}
		records = append(records, fmt.Sprintf(`Source: Earlier user message
Retention: Omitted after compaction

Role: human
Room %d?`, i), `Source: Agent execution
Retention: Omitted after compaction

Role: ai
Assistant item: final_answer_candidate
Done.`)
	}
	records = append(records, `Source: Current Task
Retention: Retained

Role: human
Next?`)
	for i, record := range records {
		source += fmt.Sprintf(`### Message %d
%s

`, i+1, record)
	}
	assert.Equal(t, [][]*gent.ModelMessage{{gent.TextParts(gent.ChatMessageTypeSystem, "Summarize."),
		human(source)}}, summary.CapturedMessages)
}

// A caller's assistant message can explain a correction. It remains part of the task
// even after a prior summary used it. The summary sees the data without the model label.
func TestRepeatedCompactionIncludesCurrentConversation(t *testing.T) {
	const key = `room:<&"taste`
	const escaped = "room:&lt;&amp;&#34;taste"
	const latest = "A</context>&B"
	var seen []string
	strategy := compaction.NewSummarization("summary").
		WithSystemPrompt("Brief.").WithUserPrompt("%s | %s").WithKeepRecent(2).
		WithContextRefresh(key, func(_ context.Context, in *gent.ContextRefreshInput) (
			*gent.ContextRefreshResult, error,
		) {
			seen = append(seen, in.CurrentText)
			parts := []gent.ContentPart{gent.TextPart(latest)}
			return &gent.ContextRefreshResult{Parts: parts}, nil
		})
	w := refreshWorker(t, &renders{}, strategy)
	prior := gent.TextParts(gent.ChatMessageTypeAI, "Earlier.")
	task := &gent.Task{Messages: []*gent.ModelMessage{
		human("Old").WithContextKey(key), prior, human("Ask."),
	}}
	require.NoError(t, task.SetInitialLoopData(&progress{codecs: w.db.registry}))
	answer, _, err := w.runner.Run(t.Context(), "review", task)
	require.NoError(t, err)
	assert.Equal(t, "Done.", answer)
	assert.Equal(t, []string{"Old", latest}, seen)
	requests := w.h.ModelRequests(gent.DefaultModelId)
	require.Len(t, requests, 3)
	revised := contextBlock(escaped, 2, "A&lt;/context&gt;&amp;B")
	for i, block := range []string{contextBlock(escaped, 1, "Old"), revised, revised} {
		require.GreaterOrEqual(t, len(requests[i].Messages), 3)
		assert.Equal(t, []*gent.ModelMessage{human(block), prior, human("Ask.")},
			requests[i].Messages[:3])
	}

	const body = `human ## Existing Summary

%s | Other records are retained separately. Their contents are not shown here.

### Message 1
Source: Current application context (data)
Retention: Retained

A</context>&B

### Message 2
Source: Current Task
Retention: Retained

Role: ai
Earlier.

### Message 3
Source: Current Task
Retention: Retained

Role: human
Ask.

`
	const previous = `### Message 1
Retention: Omitted after compaction

Role: %s
<prior_work_summary>
S1
</prior_work_summary>

`
	assert.Equal(t, [][]string{
		{"system Brief.", fmt.Sprintf(body, "None (first compaction).")},
		{"system Brief.", fmt.Sprintf(body, fmt.Sprintf(previous, gent.ChatMessageTypeHuman))},
	}, requestText(w.h.ModelRequests("summary")))
	w.h.AssertAllResponsesUsed(t)

	// The fixed archive ends at the first accepted compaction. The next worker
	// must reuse the saved assistant summary. Only new summaries use the user role.
	wantMain := requestText(requests[1:])
	require.Equal(t, "human "+summaryText(1), wantMain[0][3])
	wantMain[0][3] = "ai " + summaryBody(1)
	wantPrior := fmt.Sprintf(previous, gent.ChatMessageTypeAI)
	saved := &store{registry: w.db.registry}
	fixedCompaction(t, "v6-conversation.zip", saved)
	n := len(saved.rows)
	for _, start := range []int{0, n - 1, n} {
		t.Run(fmt.Sprintf("restore-%d", start), func(t *testing.T) {
			seen = nil
			h := refreshScript(t)
			h.ForModel(gent.DefaultModelId).Respond(genttest.Answer{Text: "Next."})
			h.ForModel("summary").Respond(genttest.Answer{Text: "S3"})
			next := runRefreshScript(t, &renders{}, h, strategy)
			state := load(t, next, saved, n, start)
			restored, err := next.runner.Restore(t.Context(), state)
			require.NoError(t, err)
			require.Equal(t, gent.RestoreReady, restored.Status, restored.Detail)
			execCtx := restored.Context
			defer execCtx.Release()
			original, err := execCtx.Task()
			require.NoError(t, err)
			assert.Equal(t, task.Messages, original.Messages)
			answer, _, err := next.runner.Continue(execCtx)
			require.NoError(t, err)
			assert.Equal(t, "Done.", answer)
			assert.Equal(t, []string{latest}, seen)
			assert.Equal(t, wantMain, requestText(next.h.ModelRequests(gent.DefaultModelId)))
			assert.Equal(t, [][]string{{"system Brief.", fmt.Sprintf(body, wantPrior)}},
				requestText(next.h.ModelRequests("summary")))
			answer, _, err = next.runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Again?")))
			require.NoError(t, err)
			assert.Equal(t, "Next.", answer)
			assert.Equal(t, []string{latest, latest}, seen)
			next.h.AssertAllResponsesUsed(t)
			rows := slices.Concat(saved.rows, next.db.rows)
			p := genttest.FromStoredBatches(t, next.db.registry, state.RunId(), rows)
			assert.Len(t, p.RunView(t).ToolCalls(), 2)
		})
	}
}

// Task order takes priority over prefix reuse. Moving an unchanged value must keep
// its revision. A change to one key must leave the other key's numbering alone.
func TestContextOrderInNewTask(t *testing.T) {
	type input struct{ messages []*gent.ModelMessage }
	type expected struct{ messages []string }
	type turn struct {
		in   input
		want expected
	}
	a := human("AB").WithContextKey("a")
	b := human("B").WithContextKey("b")
	changed := &gent.ModelMessage{Role: gent.ChatMessageTypeHuman, ContextKey: "a",
		Parts: []gent.ContentPart{gent.TextPart("A"), gent.TextPart("B")}}
	a1 := "human " + contextBlock("a", 1, "AB")
	a2 := "human " + contextBlock("a", 2, "AB")
	b1 := "human " + contextBlock("b", 1, "B")
	turns := []turn{
		{input{[]*gent.ModelMessage{a, b, human("One")}},
			expected{[]string{a1, b1, "human One"}}},
		{input{[]*gent.ModelMessage{b, a, human("Two")}},
			expected{[]string{b1, "human One", "ai OK", a1, "human Two"}}},
		{input{[]*gent.ModelMessage{human("Three"), b}},
			expected{[]string{"human One", "ai OK", a1, "human Two", "ai OK", "human Three", b1}}},
		{input{[]*gent.ModelMessage{changed, human("Four")}},
			expected{[]string{"human One", "ai OK", a1, "human Two", "ai OK", "human Three",
				b1, "ai OK", a2, "human Four"}}},
	}
	model := tt.NewMockModel()
	for range turns {
		model.AddResponse("OK", 1, 1)
	}
	runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
		&gent.Config{Runtime: tt.Runtime(model)})
	execCtx, err := runner.NewExecutionContext(t.Context(), "order")
	require.NoError(t, err)
	defer execCtx.Release()
	for i, tc := range turns {
		_, _, err := runner.NewTurn(execCtx, &gent.Task{Messages: tc.in.messages})
		require.NoError(t, err)
		assert.Equal(t, tc.want.messages, rolesAndText(model.CapturedMessages[i]))
	}
}
