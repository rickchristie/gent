package multiturntest

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/compaction"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type observedOutput struct {
	*output.TextOutput
	text  string
	reads int
}

func (out *observedOutput) Instructions() string {
	out.reads++
	return out.text
}

func systemMessages(texts ...string) []*gent.ModelMessage {
	messages := make([]*gent.ModelMessage, len(texts))
	for i, text := range texts {
		messages[i] = gent.TextParts(gent.ChatMessageTypeSystem, text)
	}
	return messages
}

func TestNewTurnOutputInstructions(t *testing.T) {
	type input struct {
		include bool
		text    string
		second  []*gent.ModelMessage
	}
	type expected struct {
		first, second []*gent.ModelMessage
		reads         int
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	caller := systemMessages("Policy.", "Language.")
	guided := systemMessages("Policy.", "Language.", "Style.")
	for _, test := range []testCase{
		{"default", input{false, "Style.", nil}, expected{caller, nil, 0}},
		{"empty guidance", input{true, "", nil}, expected{caller, nil, 2}},
		{"absent", input{true, "Style.", nil}, expected{guided, systemMessages("Style."), 2}},
		{"repeat explicit", input{true, "Style.", caller}, expected{guided, guided, 2}},
		{"replace", input{true, "Style.", systemMessages("New.")},
			expected{guided, systemMessages("New.", "Style."), 2}},
		{"clear", input{true, "Style.", systemMessages()},
			expected{guided, systemMessages("Style."), 2}},
	} {
		t.Run(test.name, func(t *testing.T) {
			model := tt.NewMockModel().AddResponse("First.", 5, 1).AddResponse("Second.", 7, 2)
			out := &observedOutput{TextOutput: output.NewTextOutput(), text: test.input.text}
			store := &memoryRecorder{codecs: gent.NewCodecRegistry()}
			runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, out), &gent.Config{
				Runtime: tt.Runtime(model),
				Codecs:  store.codecs, Recorder: store, IncludeOutputInstructions: test.input.include,
			})
			execCtx, err := runner.NewExecutionContext(t.Context(), "instructions")
			require.NoError(t, err)
			defer execCtx.Release()
			first := gent.NewTask(gent.TextPart("One."))
			first.Instructions = systemMessages("Policy.", "Language.")
			runGuidedTurn(t, runner, execCtx, first, "First.")
			retained := execCtx.Instructions()
			assert.Equal(t, caller, first.Instructions)
			first.Instructions[0].Parts[0] = gent.TextPart("Edited after admission.")
			second := gent.NewTask(gent.TextPart("Two."))
			second.Instructions = test.input.second
			runGuidedTurn(t, runner, execCtx, second, "Second.")
			assert.Equal(t, test.expected, expected{retained, execCtx.Instructions(), out.reads})
			answer := &gent.ModelMessage{Role: gent.ChatMessageTypeAI, Parts: []gent.ContentPart{
				&gent.AssistantContent{Type: gent.AssistantContentFinalAnswerCandidate,
					MessageId: firstModelItemId(t, store), Content: []gent.ContentPart{
						gent.TextPart("First.")}}}}
			assert.Equal(t, [][]*gent.ModelMessage{
				append(slices.Clone(test.expected.first), first.Messages[0]),
				append(slices.Clone(test.expected.second), first.Messages[0], answer, second.Messages[0]),
			}, model.CapturedMessages)
		})
	}
}

func runGuidedTurn(t *testing.T, runner *executor.Runner[string], execCtx *gent.ExecutionContext,
	task *gent.Task, answer string,
) {
	t.Helper()
	value, result, err := runner.NewTurn(execCtx, task)
	require.NoError(t, err)
	assert.Equal(t, answer, value)
	assert.Equal(t, &gent.ExecutionResult{TurnId: execCtx.TurnId(), Status: gent.ExecutionFinished,
		TerminationReason: gent.TerminationSuccess, Output: []gent.ContentPart{gent.TextPart(answer)}},
		result)
	saved, err := execCtx.Task()
	require.NoError(t, err)
	assert.Equal(t, task, saved)
}

func interruptGuidedTurn(t *testing.T, task *gent.Task, include bool) (string, *memoryRecorder) {
	t.Helper()
	model := tt.NewMockModel()
	out := &observedOutput{TextOutput: output.NewTextOutput(), text: "Old."}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	save := &memoryRecorder{codecs: gent.NewCodecRegistry()}
	var runId string
	save.afterSave = func(batch *gent.SaveBatch) {
		runId = batch.RunId
		if batch.Checkpoint.Phase == gent.PhaseIterationReady {
			cancel()
		}
	}
	runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, out), &gent.Config{
		Runtime:                   tt.Runtime(model),
		IncludeOutputInstructions: include, Recorder: save, Codecs: save.codecs,
	})
	value, result, err := runner.Run(ctx, "restart", task)
	require.ErrorIs(t, err, context.Canceled)
	assert.Nil(t, result)
	assert.Empty(t, value)
	assert.Zero(t, model.CallCount())
	require.Equal(t, []gent.ExecutionPhase{gent.PhaseInitial, gent.PhaseIterationReady},
		save.phases)
	return runId, save
}

func TestRestoreOutputInstructions(t *testing.T) {
	type input struct {
		caller          []*gent.ModelMessage
		before, after   bool
		nextDescription string
	}
	type expected struct {
		resumed, next []*gent.ModelMessage
		reads         int
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, test := range []testCase{
		{"changed guidance", input{systemMessages("Rule."), true, true, "New."},
			expected{systemMessages("Rule.", "Old."), systemMessages("New."), 1}},
		{"same words from caller", input{systemMessages("Old."), true, false, ""},
			expected{systemMessages("Old.", "Old."), nil, 0}},
		{"enable", input{systemMessages("Rule."), false, true, "New."},
			expected{systemMessages("Rule."), systemMessages("New."), 1}},
		{"disable", input{nil, true, false, ""}, expected{systemMessages("Old."), nil, 0}},
		{"empty guidance", input{systemMessages(), true, true, ""},
			expected{systemMessages("Old."), nil, 1}},
	} {
		t.Run(test.name, func(t *testing.T) {
			task := gent.NewTask(gent.TextPart("One."))
			task.Instructions = test.input.caller
			runId, save := interruptGuidedTurn(t, task, test.input.before)
			for start := 0; start <= len(save.batches); start++ {
				t.Run(fmt.Sprintf("snapshot-after-%d", start), func(t *testing.T) {
					codecs := gent.NewCodecRegistry()
					state := gent.NewRunState(runId)
					if start != 0 {
						state = fixtureState(t, codecs, save.states[start-1])
					}
					for _, data := range save.batches[start:] {
						applyFixtureBatch(t, codecs, data, state.Apply, gent.ApplyApplied)
					}
					tail := &memoryRecorder{codecs: codecs}
					model := tt.NewMockModel().AddResponse("First.", 5, 1).AddResponse("Next.", 7, 2)
					out := &observedOutput{TextOutput: output.NewTextOutput(), text: test.input.nextDescription}
					worker := executor.NewRunner(react.NewLoop(gent.DefaultModelId, out), &gent.Config{
						Runtime:                   tt.Runtime(model),
						IncludeOutputInstructions: test.input.after, Codecs: codecs, Recorder: tail,
					})
					restored, err := worker.Restore(t.Context(), state)
					require.NoError(t, err)
					require.Equal(t, gent.RestoreReady, restored.Status, restored.Detail)
					execCtx := restored.Context
					defer execCtx.Release()
					assert.Equal(t, test.expected.resumed, execCtx.Instructions())
					reply, result, err := worker.Continue(execCtx)
					require.NoError(t, err)
					assert.Equal(t, "First.", reply)
					assert.Equal(t, gent.ExecutionFinished, result.Status)
					assert.Zero(t, out.reads)
					want := append(slices.Clone(test.expected.resumed), task.Messages[0])
					assert.Equal(t, [][]*gent.ModelMessage{want}, model.CapturedMessages)
					before := execCtx.Instructions()
					last := len(tail.batches)
					next := gent.NewTask(gent.TextPart("Two."))
					runGuidedTurn(t, worker, execCtx, next, "Next.")
					assert.Equal(t, test.expected, expected{before, execCtx.Instructions(), out.reads})
					view := gent.NewRunView(runId)
					checkSavedTurn(t, view, codecs, save.batches, task, test.expected.resumed)
					checkSavedTurn(t, view, codecs, tail.batches[:last], task, test.expected.resumed)
					checkSavedTurn(t, view, codecs, tail.batches[last:], next, test.expected.next)
					require.NoError(t, gent.ValidateBundle(*view, codecs))
				})
			}
		})
	}
}

func checkSavedTurn(t *testing.T, view *gent.RunView, codecs *gent.CodecRegistry, batches [][]byte,
	task *gent.Task, prefix []*gent.ModelMessage,
) {
	t.Helper()
	for _, data := range batches {
		applyFixtureBatch(t, codecs, data, view.Apply, gent.ApplyApplied)
		checkpoint := view.Checkpoint.Contexts[0]
		assert.Equal(t, prefix, checkpoint.Instructions)
		original, err := codecs.Decode(checkpoint.Task)
		require.NoError(t, err)
		assert.Equal(t, task, original)
	}
}

func TestInvalidOutputInstructionsPreserveUnfinishedTurn(t *testing.T) {
	task := gent.NewTask(gent.TextPart("One."))
	runId, save := interruptGuidedTurn(t, task, true)
	tail := &memoryRecorder{codecs: gent.NewCodecRegistry()}
	state := fixtureState(t, tail.codecs, save.states[len(save.states)-1])
	model := tt.NewMockModel().AddResponse("First.", 5, 1)
	out := &observedOutput{TextOutput: output.NewTextOutput(), text: "\xff"}
	worker := executor.NewRunner(react.NewLoop(gent.DefaultModelId, out), &gent.Config{
		Runtime:                   tt.Runtime(model),
		IncludeOutputInstructions: true, Codecs: tail.codecs, Recorder: tail,
	})
	restored, err := worker.Restore(t.Context(), state)
	require.NoError(t, err)
	require.Equal(t, gent.RestoreReady, restored.Status, restored.Detail)
	execCtx := restored.Context
	defer execCtx.Release()
	value, result, err := worker.NewTurn(execCtx, gent.NewTask(gent.TextPart("Replace.")))
	assert.EqualError(t, err, fmt.Sprintf(
		"gent: prepare NewTurn instructions for run %q: gent: invalid UTF-8 in Output.Instructions",
		runId))
	assert.Equal(t, "", value)
	assert.Nil(t, result)
	assert.Empty(t, tail.batches)
	assert.Equal(t, systemMessages("Old."), execCtx.Instructions())
	value, result, err = worker.Continue(execCtx)
	require.NoError(t, err)
	assert.Equal(t, "First.", value)
	assert.Equal(t, gent.ExecutionFinished, result.Status)
	assert.Equal(t, 1, out.reads)
	assert.Equal(t, [][]*gent.ModelMessage{{
		gent.TextParts(gent.ChatMessageTypeSystem, "Old."), task.Messages[0],
	}}, model.CapturedMessages)
}

func TestOutputInstructionsSurviveCompactionAndCorrection(t *testing.T) {
	type decision struct {
		Score int8 `json:"score"`
	}
	out, err := output.NewJsonOutput[decision]()
	require.NoError(t, err)
	model := tt.NewMockModel().AddResponse(`{"score":128}`, 4, 1).AddResponse(`{"score":7}`, 8, 1)
	summary := tt.NewMockModel().WithName("summary").AddResponse("Score the order.", 5, 1).
		AddResponse("Try a valid score.", 6, 1)
	store := &memoryRecorder{codecs: gent.NewCodecRegistry()}
	runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, out), &gent.Config{
		Runtime:  gent.NewRuntime(gent.ModelRegistry{gent.DefaultModelId: model, "summary": summary}),
		Recorder: store, Codecs: store.codecs, IncludeOutputInstructions: true,
		CompactionTrigger:  eachIterationCompaction{},
		CompactionStrategy: compaction.NewSummarization("summary"),
		Limits:             gent.DefaultLimits(),
	})
	execCtx, err := runner.NewExecutionContext(t.Context(), "correction")
	require.NoError(t, err)
	defer execCtx.Release()
	task := gent.NewTask(gent.TextPart("Score the order."))
	// Only origin identifies automatic guidance. The same text from the caller must survive.
	task.Instructions = systemMessages("Use the supplied rubric.", out.Instructions())
	answer, result, err := runner.NewTurn(execCtx, task)
	require.NoError(t, err)
	assert.Equal(t, decision{Score: 7}, answer)
	assert.Equal(t, gent.ExecutionFinished, result.Status)
	assert.Equal(t, 2, summary.CallCount())
	require.Len(t, model.CapturedMessages, 2)
	want := systemMessages("Use the supplied rubric.", out.Instructions(), out.Instructions())
	for _, messages := range model.CapturedMessages {
		var system []*gent.ModelMessage
		for i, message := range messages {
			if message.Role == gent.ChatMessageTypeSystem {
				assert.Equal(t, len(system), i)
				system = append(system, message)
			}
		}
		assert.Equal(t, want, system)
	}
	assertCalls := func(t *testing.T, main, summaries []*gent.ModelCallRequest) {
		t.Helper()
		configured := gent.NewModelCallRequest(nil)
		require.NoError(t, out.Configure(configured))
		for _, request := range main {
			assert.Equal(t, want, request.Messages[:len(want)])
			assert.Equal(t, configured.Options.ResponseSchema, request.Options.ResponseSchema)
			assert.Equal(t, configured.Options.ResponseMIMEType, request.Options.ResponseMIMEType)
			assert.Equal(t, configured.Options.ResponseModalities, request.Options.ResponseModalities)
		}
		for _, request := range summaries {
			assert.Equal(t, task.Instructions, request.Messages[:len(task.Instructions)])
			assert.Equal(t, task.Messages[0], request.Messages[len(task.Instructions)])
			last := request.Messages[len(request.Messages)-1]
			assert.Equal(t, gent.TextParts(gent.ChatMessageTypeHuman,
				compaction.DefaultSummarizationPrompt), last)
			assert.Nil(t, request.Options.ResponseSchema)
			assert.Empty(t, request.Options.ResponseMIMEType)
			assert.Nil(t, request.Options.ResponseModalities)
			assert.Nil(t, request.Options.Tools)
		}
	}
	assertCalls(t, model.CapturedRequests, summary.CapturedRequests)
	// The correction and rejected answer form one required group. The second summary
	// receives both in place. The next main call still receives the originals once.
	second := model.CapturedMessages[1]
	require.Len(t, second, len(want)+4)
	pair := second[len(second)-2:]
	require.Len(t, pair[0].Parts, 1)
	candidate := pair[0].Parts[0].(*gent.AssistantContent)
	assert.Equal(t, &gent.ModelMessage{Role: gent.ChatMessageTypeAI,
		Parts: []gent.ContentPart{&gent.AssistantContent{
			Type: gent.AssistantContentFinalAnswerCandidate, MessageId: candidate.MessageId,
			Content: []gent.ContentPart{gent.TextPart(`{"score":128}`)},
		}}}, pair[0])
	assert.Equal(t, gent.ChatMessageTypeHuman, pair[1].Role)
	require.NotEmpty(t, pair[1].Parts)
	firstSummary := model.CapturedMessages[0][len(want)+1]
	prompt := gent.TextParts(gent.ChatMessageTypeHuman, compaction.DefaultSummarizationPrompt)
	assert.Equal(t, slices.Concat(task.Instructions, task.Messages, []*gent.ModelMessage{firstSummary},
		pair, []*gent.ModelMessage{prompt}), summary.CapturedMessages[1])
	view := gent.NewRunView(execCtx.RunId())
	checkSavedTurn(t, view, store.codecs, store.batches, task, want)

	// Resume immediately before the second compaction. A worker with different admission
	// settings must still see both saved prefixes, including the caller's repeated text.
	end := slices.Index(store.phases, gent.PhaseCompactionCompleted) + 1
	require.Positive(t, end)
	next := slices.Index(store.phases[end:], gent.PhaseCompactionCompleted)
	require.Positive(t, next)
	end += next
	for _, start := range []int{0, end - 1, end} {
		t.Run(fmt.Sprintf("snapshot-after-%d", start), func(t *testing.T) {
			loop := react.NewLoop(gent.DefaultModelId, out)
			codecs, err := gent.NewConfiguredCodecRegistry(loop)
			require.NoError(t, err)
			state := gent.NewRunState(execCtx.RunId())
			if start != 0 {
				state = fixtureState(t, codecs, store.states[start-1])
			}
			for _, data := range store.batches[start:end] {
				applyFixtureBatch(t, codecs, data, state.Apply, gent.ApplyApplied)
			}
			main := tt.NewMockModel().AddResponse(`{"score":7}`, 8, 1)
			summaryModel := tt.NewMockModel().WithName("summary").AddResponse("Try a valid score.", 6, 1)
			worker := executor.NewRunner(loop, &gent.Config{
				Runtime: gent.NewRuntime(gent.ModelRegistry{
					gent.DefaultModelId: main, "summary": summaryModel,
				}),
				Codecs: codecs, Recorder: &memoryRecorder{codecs: codecs},
				CompactionTrigger:  eachIterationCompaction{},
				CompactionStrategy: compaction.NewSummarization("summary"),
				Limits:             gent.DefaultLimits(),
			})
			value, result, err := worker.Resume(t.Context(), state)
			require.NoError(t, err)
			assert.Equal(t, decision{Score: 7}, value)
			assert.Equal(t, gent.ExecutionFinished, result.Status)
			require.Len(t, main.CapturedRequests, 1)
			require.Len(t, summaryModel.CapturedRequests, 1)
			assertCalls(t, main.CapturedRequests, summaryModel.CapturedRequests)
			assert.Equal(t, summary.CapturedMessages[1:], summaryModel.CapturedMessages)
			assert.Equal(t, model.CapturedMessages[1:], main.CapturedMessages)
		})
	}
}
