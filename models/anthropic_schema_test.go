package models

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/rickchristie/gent/output"
	"github.com/rickchristie/gent/schema"
	"github.com/stretchr/testify/assert"
)

// The first answer fits int8 but exceeds the application's maximum. The second answer
// must pass through the same native grammar and the original local validator.
func TestAnthropicIntegerBoundsCorrection(t *testing.T) {
	type assessment struct {
		Score   int8    `json:"score"`
		Samples []int16 `json:"samples"`
	}
	out, err := output.NewJsonOutput[assessment](
		schema.Field("score").Description("Quality.").Min(0).Max(100))
	if !assert.NoError(t, err) {
		return
	}
	original := gent.NewModelCallRequest(nil)
	if !assert.NoError(t, out.Configure(original)) {
		return
	}
	const accepted = `{"score":100,"samples":[-32768,32767]}`
	answers := []string{`{"score":101,"samples":[]}`, accepted}
	var formats []any
	client := &http.Client{Transport: responseTransport(func(request *http.Request) (
		*http.Response, error,
	) {
		if len(formats) == len(answers) {
			return nil, fmt.Errorf("unexpected request after corrected answer")
		}
		var body map[string]any
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			return nil, err
		}
		answer := answers[len(formats)]
		formats = append(formats, body["output_config"])
		return fixtureHTTP(providerTextResponse(t, "anthropic", answer), "application/json"), nil
	})}
	loop := react.NewLoop(gent.DefaultModelId, out)
	runner, execCtx := newModelExecution(t, context.Background(), loop,
		&gent.Config{Runtime: tt.Runtime(fixtureModel("anthropic", client))})
	value, result, err := runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Assess quality.")))
	if !assert.NoError(t, err) {
		return
	}
	assert.Equal(t, assessment{100, []int16{-32768, 32767}}, value)
	assert.Equal(t, &gent.ExecutionResult{
		Status: gent.ExecutionFinished, TurnId: execCtx.TurnId(),
		TerminationReason: gent.TerminationSuccess,
		Output:            []gent.ContentPart{gent.TextContent{Text: accepted}},
	}, result)
	assert.Equal(t, 1, execCtx.Stats().GetCounter(gent.SCOutputLocalRejectedTotal))
	want := map[string]any{"format": map[string]any{"type": "json_schema", "schema": map[string]any{
		"type": "object", "additionalProperties": false, "required": []any{"score", "samples"},
		"properties": map[string]any{
			"score": map[string]any{"type": "integer",
				"description": "Quality. Minimum 0 (inclusive). Maximum 100 (inclusive)."},
			"samples": map[string]any{"anyOf": []any{
				map[string]any{"type": "array", "items": map[string]any{"type": "integer",
					"description": "Minimum -32768 (inclusive). Maximum 32767 (inclusive)."}},
				map[string]any{"type": "null"},
			}},
		},
	}}}
	assert.Equal(t, []any{want, want}, formats)
	var schemas []map[string]any
	var controls []any
	for _, item := range providerEvents(execCtx) {
		switch event := item.(type) {
		case *gent.BeforeModelCallEvent:
			schemas = append(schemas, event.Request.Options.ResponseSchema)
		case *gent.AfterModelCallEvent:
			controls = append(controls, event.Response.Info.RawGenerationInfo["output_schema"])
		}
	}
	full := original.Options.ResponseSchema
	assert.Equal(t, []map[string]any{full, full}, schemas)
	control := map[string]any{
		"native": true, "profile": "anthropic", "reason": "Gent checks integer bounds locally.",
	}
	assert.Equal(t, []any{control, control}, controls)
}
