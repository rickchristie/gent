package toolchain

import (
	"context"
	"testing"
	"time"

	"github.com/rickchristie/gent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNativeTemporalArguments(t *testing.T) {
	type schedule struct {
		Name      string        `json:"name"`
		StartTime time.Time     `json:"start_time"`
		Duration  time.Duration `json:"duration"`
		Count     int           `json:"count"`
	}
	type input struct{ args string }
	type expected struct {
		name, start, duration string
		count                 int
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	const utc = "2026-01-20T10:30:00Z"
	const east = "2026-01-20T10:30:00+05:00"
	const west = "2026-01-20T10:30:00-08:00"
	cases := []testCase{
		{"date only", input{`{"start_time":"2026-01-20"}`}, expected{start: "2026-01-20T00:00:00Z"}},
		{"another date", input{`{"start_time":"2025-12-25"}`}, expected{start: "2025-12-25T00:00:00Z"}},
		{"RFC3339", input{`{"start_time":"2026-01-20T10:30:00Z"}`}, expected{start: utc}},
		{"east", input{`{"start_time":"2026-01-20T10:30:00+05:00"}`}, expected{start: east}},
		{"west", input{`{"start_time":"2026-01-20T10:30:00-08:00"}`}, expected{start: west}},
		{"ISO without zone", input{`{"start_time":"2026-01-20T10:30:00"}`}, expected{start: utc}},
		{"space separator", input{`{"start_time":"2026-01-20 10:30:00"}`}, expected{start: utc}},
		{"hours and minutes", input{`{"duration":"1h30m"}`}, expected{duration: "1h30m0s"}},
		{"hours to seconds", input{`{"duration":"2h45m30s"}`}, expected{duration: "2h45m30s"}},
		{"minutes", input{`{"duration":"30m"}`}, expected{duration: "30m0s"}},
		{"seconds", input{`{"duration":"45s"}`}, expected{duration: "45s"}},
		{"milliseconds", input{`{"duration":"500ms"}`}, expected{duration: "500ms"}},
		{"mixed units", input{`{"duration":"1h2m3s4ms"}`}, expected{duration: "1h2m3.004s"}},
		{"mixed fields",
			input{`{"name":"test-event","start_time":"2026-06-15","duration":"2h30m","count":42}`},
			expected{"test-event", "2026-06-15T00:00:00Z", "2h30m0s", 42}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var received []expected
			tool := gent.DefineTool("schedule", func(_ context.Context, _ gent.LoopData, s schedule) (
				*gent.ToolExecutionResponse, error,
			) {
				got := expected{name: s.Name, count: s.Count}
				if !s.StartTime.IsZero() {
					got.start = s.StartTime.Format(time.RFC3339)
				}
				if s.Duration != 0 {
					got.duration = s.Duration.String()
				}
				received = append(received, got)
				return &gent.ToolExecutionResponse{Status: gent.ToolExecuted}, nil
			}).ParameterSchema(nil).MustBuild()
			record, _ := runNativeTestCall(t, New().RegisterTool(tool), &gent.Config{},
				nativeCall("schedule", tc.input.args))
			assert.Equal(t, &gent.ToolExecutionResponse{Status: gent.ToolExecuted}, record.Execution())
			assert.Equal(t, []expected{tc.expected}, received)
		})
	}
}

func TestTransformArgsReflectPreservesTimeAndUntypedText(t *testing.T) {
	type request struct {
		Date time.Time      `json:"date"`
		Data map[string]any `json:"data"`
	}
	tool := gent.DefineTool("schedule", func(context.Context, gent.LoopData, request) (
		*gent.ToolExecutionResponse, error,
	) {
		panic("conversion must not call the tool")
	}).ParameterSchema(nil).MustBuild()
	at := time.Date(2026, 1, 20, 0, 0, 0, 123, time.UTC)
	value, err := TransformArgsReflect(tool, map[string]any{
		"date": at, "data": map[string]any{"date": "2026-01-20"},
	})
	require.NoError(t, err)
	assert.Equal(t, request{at, map[string]any{"date": "2026-01-20"}}, value)
}

func TestNativeUntypedDateStaysText(t *testing.T) {
	var received map[string]any
	tool := gent.DefineTool("echo", func(_ context.Context, _ gent.LoopData, args map[string]any) (
		*gent.ToolExecutionResponse, error,
	) {
		received = args
		return &gent.ToolExecutionResponse{Status: gent.ToolExecuted}, nil
	}).ParameterSchema(nil).MustBuild()
	record, _ := runNativeTestCall(t, New().RegisterTool(tool), &gent.Config{},
		nativeCall("echo", `{"date":"2026-01-20"}`))
	assert.Equal(t, &gent.ToolExecutionResponse{Status: gent.ToolExecuted}, record.Execution())
	assert.Equal(t, map[string]any{"date": "2026-01-20"}, received)
}
