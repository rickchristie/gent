package models

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/compaction"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/rickchristie/gent/output"
	"github.com/rickchristie/gent/toolchain"
	"github.com/stretchr/testify/assert"
)

func providerTextResponse(t *testing.T, provider, text string) string {
	t.Helper()
	encoded, err := json.Marshal(text)
	if !assert.NoError(t, err) {
		t.FailNow()
	}
	return strings.ReplaceAll(providerResponse(provider, 3), `"{\"value\":3}"`, string(encoded))
}

type compactionCallChoice struct{}

func (compactionCallChoice) beforeModelCall(_ context.Context,
	event *gent.BeforeModelCallEvent,
) error {
	if event.StreamTopicId == "compaction" || event.Provider == "ollama" {
		return nil
	}
	// Require the two tool turns before the answer where the endpoint supports tool choice.
	// This makes the test's execution contract explicit instead of trusting a prompt alone.
	event.Request.Options.ToolChoice = "none"
	if event.Iteration <= 2 {
		event.Request.Options.ToolChoice = "required"
	}
	return nil
}

// Use the same runner path for fixtures and live checks. Two compactions must retain the area,
// and the second compaction must retain a complete native tool call and result for replay.
func checkProviderCompaction(t *testing.T, base context.Context, model gent.Model, record string) {
	t.Helper()
	type compactionValue struct {
		Area   string `json:"area"`
		First  string `json:"first"`
		Second string `json:"second"`
	}
	type expected struct {
		value        compactionValue
		content      string
		reason       gent.TerminationReason
		calls        []providerLookupInput
		compactions  int
		summaryCalls int
		mainCalls    int
		err          error
	}
	actual := expected{}
	tool := gent.DefineTool("lookup", func(
		_ context.Context, _ gent.LoopData, input providerLookupInput,
	) (
		*gent.ToolExecutionResponse, error,
	) {
		actual.calls = append(actual.calls, input)
		return capturedToolResponse(fmt.Sprintf("%s-%d", record, input.ID), nil)
	}).Description("Read the record for the supplied id.").MustBuild()
	// Enforce the answer format through Gent's output contract. The test concerns retained facts
	// and native history, so a model's optional prose must not determine whether it can finish.
	out, err := output.NewJsonOutput[compactionValue]()
	if !assert.NoError(t, err) {
		return
	}
	agent := react.NewLoop(gent.DefaultModelId, out).WithCallOptions(gent.WithMaxTokens(2048))
	const historyRules = `Use history and tools to answer exactly.
The prior_work_summary is saved history. Tool calls and results in that summary are completed work.
Use those results without repeating completed calls.
When the last request asks for a handoff, write it in plain text, even before the first result.
The handoff is for another agent. Only the final answer to the customer uses JSON.`
	// A manual JSON instruction would also tell the summary model to return a final
	// answer. Apply the output processor's instructions only to the main calls.
	task := liveTask(historyRules,
		`Read the saved area from history. Call lookup with id 7, wait for its result,
then call lookup with id 8. Make each call exactly once, in separate turns.
Return a JSON object with area, first, and second.
Use the saved area and the two exact record texts.
Do not add any other fields or text.`)
	for _, text := range []string{
		"The saved area is Tebet.", "Keep the saved area for the final answer.", "Now read the record.",
	} {
		task.Messages = append(task.Messages, gent.TextParts(gent.ChatMessageTypeHuman, text))
	}
	config := &gent.Config{Runtime: tt.Runtime(model),
		IncludeOutputInstructions: true,
		ToolChain:                 toolchain.New().RegisterTool(tool), Limits: liveLimits(),
		CompactionTrigger: compaction.NewStatThresholdTrigger().OnCounter(gent.SCToolCalls, 1),
		CompactionStrategy: compaction.NewSummarization(gent.DefaultModelId).
			WithKeepRecent(1),
		Hooks: &gent.Hooks{BeforeModelCall: (compactionCallChoice{}).beforeModelCall}}
	runner, execCtx := newModelExecution(t, base, agent, config)
	defer logCompactionFailure(t, execCtx)
	var result *gent.ExecutionResult
	actual.value, result, actual.err = runner.NewTurn(execCtx, task)
	if !assert.NoError(t, actual.err) {
		return
	}
	actual.content, actual.reason = gent.ContentText(result.Output), result.TerminationReason
	actual.compactions = execCtx.Stats().GetCounter(gent.SCCompactions)
	var summaries []*gent.MessageContent
	for _, entry := range config.Recorder.(*modelTestStore).view.History.Entries {
		if entry.Kind != gent.HistorySummary {
			continue
		}
		assert.Equal(t, gent.RecordCompactedSynthetic, entry.Origin)
		if assert.Len(t, entry.Messages, 1) {
			message := entry.Messages[0]
			assert.Equal(t, gent.ChatMessageTypeHuman, message.Role)
			assert.Nil(t, message.Continuation)
			summaries = append(summaries, message)
		}
	}
	if !assert.Len(t, summaries, 2) {
		return
	}
	for _, event := range providerEvents(execCtx) {
		before, ok := event.(*gent.BeforeModelCallEvent)
		if !ok {
			continue
		}
		messages := before.Request.Messages
		if before.StreamTopicId == "compaction" {
			if !assert.GreaterOrEqual(t, len(messages), 2) {
				return
			}
			assert.Equal(t, gent.TextParts(gent.ChatMessageTypeSystem, historyRules), messages[0])
			assert.Equal(t, task.Messages[0], messages[1])
			assert.Nil(t, before.Request.Options.ResponseSchema)
			actual.summaryCalls++
			continue
		}
		actual.mainCalls++
		if !assert.GreaterOrEqual(t, len(messages), 2) {
			return
		}
		assert.Equal(t, gent.TextParts(gent.ChatMessageTypeSystem, historyRules), messages[0])
		assert.Equal(t, gent.TextParts(gent.ChatMessageTypeSystem, out.Instructions()), messages[1])
		if actual.mainCalls == 1 {
			continue
		}
		if actual.mainCalls > len(summaries)+1 {
			t.Error("unexpected model call after compaction")
			continue
		}
		summaryIndex := len(task.Instructions) + 1 + len(task.Messages)
		if !assert.GreaterOrEqual(t, len(messages), summaryIndex+2) {
			return
		}
		assert.Equal(t, gent.ChatMessageTypeHuman, messages[summaryIndex].Role)
		assert.Equal(t, summaries[actual.mainCalls-2].Parts, messages[summaryIndex].Parts)
		assert.Nil(t, messages[summaryIndex].Continuation)
		assert.NotNil(
			t,
			messages[summaryIndex+1].Continuation,
			"recent native tool evidence must survive",
		)
		assert.Equal(t, gent.ChatMessageTypeTool, messages[len(messages)-1].Role)
	}
	answer := compactionValue{"Tebet", record + "-7", record + "-8"}
	encoded, err := json.Marshal(answer)
	if !assert.NoError(t, err) {
		return
	}
	want := expected{answer, string(encoded), gent.TerminationSuccess,
		[]providerLookupInput{{ID: 7}, {ID: 8}}, 2, 2, 3, nil}
	assert.Equal(t, want, actual)
	// A saved compacted run must retain its accepted value without another model or tool call.
	saved := config.Recorder.(*modelTestStore).saved
	for range 2 {
		restoredRunner, restoredCtx := restoreModelExecution(t, base, agent, &gent.Config{
			IncludeOutputInstructions: true,
			ToolChain:                 config.ToolChain, Limits: liveLimits(),
			CompactionTrigger: compaction.NewStatThresholdTrigger().OnCounter(gent.SCToolCalls, 1),
			CompactionStrategy: compaction.NewSummarization(gent.DefaultModelId).
				WithKeepRecent(1),
		}, saved)
		value, restored, err := restoredRunner.GetLastTurnResult(restoredCtx)
		assert.NoError(t, err)
		assert.Equal(t, answer, value)
		assert.Equal(t, result, restored)
	}
	assert.Equal(t, want.calls, actual.calls)
}

// Only test records and model text appear here. Keep credentials and opaque provider items out.
func logCompactionFailure(t *testing.T, execCtx *gent.ExecutionContext) {
	t.Helper()
	if !t.Failed() {
		return
	}
	for _, event := range providerEvents(execCtx) {
		after, ok := event.(*gent.AfterModelCallEvent)
		if !ok || after.Response == nil {
			continue
		}
		for _, choice := range after.Response.Choices {
			t.Logf("topic=%s iteration=%d completion=%+v info=%+v", after.StreamTopicId,
				after.Iteration, choice.Completion, after.Response.Info)
			// Phase labels can explain why visible text is not an answer candidate. Keep all
			// readable items in the failure report without printing native opaque content.
			for _, part := range choice.Parts {
				if content, ok := part.(*gent.AssistantContent); ok {
					t.Logf("content=%s text=%q", content.Type, gent.ContentText(content.Content))
				}
			}
			for _, call := range choice.ToolCalls() {
				t.Logf("tool=%s arguments=%s", call.FunctionCall.Name, call.FunctionCall.Arguments)
			}
		}
	}
}

func TestProvidersRepeatedCompaction(t *testing.T) {
	type input struct {
		provider      string
		emptyThinking bool
		knownModel    bool
	}
	type expected struct{ requests int }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	var cases []testCase
	for _, provider := range testProviders {
		cases = append(cases, testCase{provider, input{provider: provider}, expected{5}})
		cases = append(cases, testCase{provider + " with model identity",
			input{provider: provider, knownModel: true}, expected{5}})
	}
	cases = append(cases, testCase{"anthropic empty signed thinking",
		input{provider: "anthropic", emptyThinking: true}, expected{5}})
	cases = append(cases, testCase{"anthropic empty signed thinking with model identity",
		input{provider: "anthropic", emptyThinking: true, knownModel: true}, expected{5}})
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			requests := 0
			var recent []json.RawMessage
			client := &http.Client{Transport: responseTransport(func(request *http.Request) (
				*http.Response, error,
			) {
				if request.Method == http.MethodGet {
					return fixtureHTTP(routerFixture, "application/json"), nil
				}
				requests++
				if requests == 3 || requests == 4 {
					if test.input.knownModel {
						items, err := assistantExchange(request)
						if err != nil {
							return nil, err
						}
						if requests == 3 {
							recent = items
							assert.NotEmpty(t, recent)
						} else {
							assert.Equal(t, recent, items)
						}
					} else if test.input.provider == "anthropic" {
						err := checkThinkingExchange(t, request, requests, test.input.emptyThinking)
						if err != nil {
							return nil, err
						}
					}
				}
				var response string
				switch requests {
				case 1:
					response = providerResponse(test.input.provider, 0)
					if test.input.knownModel {
						field := "model"
						if test.input.provider == "gemini" || test.input.provider == "vertexai" {
							field = "modelVersion"
						}
						response = fmt.Sprintf(`{%q:"fixture/model",%s`, field, response[1:])
					}
					if test.input.emptyThinking {
						response = strings.Replace(response, `"thinking":"Read the record."`,
							`"thinking":""`, 1)
					}
				case 2, 4:
					response = providerTextResponse(t, test.input.provider,
						"The saved area is Tebet. The first record is record-seven-7.")
				case 3:
					response = strings.ReplaceAll(providerResponse(test.input.provider, 0), "call-7", "call-8")
					response = strings.ReplaceAll(response, ":7", ":8")
				case 5:
					response = providerTextResponse(t, test.input.provider,
						`{"area":"Tebet","first":"record-seven-7","second":"record-seven-8"}`)
				default:
					return nil, fmt.Errorf("unexpected compaction request %d", requests)
				}
				return fixtureHTTP(response, "application/json"), nil
			})}
			checkProviderCompaction(t, context.Background(), fixtureModel(test.input.provider, client),
				"record-seven")
			assert.Equal(t, test.expected, expected{requests})
		})
	}
}

// The exchange leaves the recent window between requests 3 and 4. A compatible
// summary must receive the exact native items previously used by the main model.
func assistantExchange(req *http.Request) ([]json.RawMessage, error) {
	var body struct {
		Input, Contents, Messages []json.RawMessage
	}
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		return nil, err
	}
	var result []json.RawMessage
	for _, collection := range [][]json.RawMessage{body.Input, body.Contents, body.Messages} {
		for _, item := range collection {
			var fields struct{ Role, Type string }
			if err := json.Unmarshal(item, &fields); err != nil {
				return nil, err
			}
			if fields.Role == "assistant" || fields.Role == "model" ||
				fields.Type == "reasoning" || fields.Type == "function_call" {
				result = append(result, item)
			}
		}
	}
	return result, nil
}

// If the original response lacks a model ID, only the main request has a native
// replay contract. The summary uses the portable tool call without signed thinking.
func checkThinkingExchange(t *testing.T, req *http.Request, number int, empty bool) error {
	t.Helper()
	type message struct {
		Role    string
		Content json.RawMessage
	}
	type body struct{ Messages []message }
	var value body
	if err := json.NewDecoder(req.Body).Decode(&value); err != nil {
		return err
	}
	var assistant []json.RawMessage
	for _, msg := range value.Messages {
		if msg.Role == "assistant" {
			assistant = append(assistant, msg.Content)
		}
	}
	if !assert.Len(t, assistant, 1) {
		return fmt.Errorf("request %d needs one assistant exchange", number)
	}
	const call = `{"type":"tool_use","id":"call-7","name":"lookup","input":{"id":7}}`
	want := "[" + call + "]"
	if number == 3 {
		thinking := "Read the record."
		if empty {
			thinking = ""
		}
		want = fmt.Sprintf(`[{"type":"thinking","thinking":%q,"signature":"sealed"},%s]`,
			thinking, call)
	}
	assert.JSONEq(t, want, string(assistant[0]))
	return nil
}
