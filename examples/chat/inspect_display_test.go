package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// This concrete error is recoverable. Its boolean map key has no ordinary JSON encoding.
type displayProblem map[bool]string

func (p displayProblem) Error() string {
	if p == nil {
		return "No diagnostic details supplied."
	}
	return p[false]
}

type displayAudit struct {
	Reason string `json:"-"`
}

type displaySummary struct{ Reason string }

func (displaySummary) MarshalJSON() ([]byte, error) { return []byte(`{}`), nil }

type displayProblemCodec struct{ fail bool }

func (*displayProblemCodec) Type() string { return "test.provider-problem" }
func (*displayProblemCodec) Version() int { return 1 }
func (c *displayProblemCodec) Encode(value any) (json.RawMessage, error) {
	if c.fail {
		return nil, errors.New("test provider codec unavailable")
	}
	p := value.(displayProblem)
	if p == nil {
		return json.RawMessage(`{"details":"absent"}`), nil
	}
	return json.Marshal(p.Error())
}
func (*displayProblemCodec) Decode(raw json.RawMessage) (any, error) {
	if string(raw) == `{"details":"absent"}` {
		return displayProblem(nil), nil
	}
	var message string
	err := json.Unmarshal(raw, &message)
	return displayProblem{false: message}, err
}

type displayFiles struct {
	gent.AttachmentStore
	reads int
}

func (s *displayFiles) Open(ctx context.Context, ref *gent.AttachmentRef) (io.ReadCloser, error) {
	s.reads++
	return s.AttachmentStore.Open(ctx, ref)
}

type displayLoop struct {
	failure error
	audit   any
	native  []*gent.ModelMessage
}

func (displayLoop) Output() gent.Output[string] { return output.NewTextOutput() }

func (loop displayLoop) Next(execCtx *gent.ExecutionContext) (*gent.AgentLoopResult, error) {
	task, err := execCtx.Task()
	if err != nil {
		return nil, err
	}
	if loop.audit != nil {
		execCtx.PublishCommonEvent("app:audit", "Provider audit", loop.audit)
	}
	tool := &gent.ToolDefinition{Type: "function", Function: &gent.FunctionDefinition{
		Name: "get_policy", Description: "Read the policy.",
		Parameters: map[string]any{"type": "object", "properties": map[string]any{
			"policy_id": map[string]any{"type": "string"}}}}}
	// Native evidence belongs to the loop. It cannot come from a submitted task.
	for _, m := range loop.native {
		entry := &gent.HistoryEntry{Messages: []*gent.MessageContent{{
			Role: m.Role, Parts: m.Parts, Continuation: m.Continuation,
		}}}
		if err := execCtx.AppendRecord(entry, true); err != nil {
			return nil, err
		}
	}
	req := gent.NewModelCallRequest(append(loop.native, task.Messages...),
		gent.WithOptions(&gent.CallOptions{Tools: []*gent.ToolDefinition{tool}}))
	sent := execCtx.PublishBeforeModelCall("fixture", req)
	execCtx.PublishAfterModelCall("fixture", sent.Request, nil, 0, loop.failure,
		gent.WithModelCallId(sent.ModelCallId))
	execCtx.Stop()
	return &gent.AgentLoopResult{Action: gent.LAContinue}, nil
}

func TestRunViewDisplayFromSavedBatches(t *testing.T) {
	const prompt = "Check the policy for this account."
	const message = "access denied"
	long := strings.Repeat("ab", 50<<10)
	changed := strings.Repeat("cd", 50<<10)
	type input struct {
		prompt, replacement string
		failure             error
	}
	type expected struct{ bodies []string }
	type testCase struct {
		name string
		input
		expected
	}
	for _, tc := range []testCase{
		{"provider", input{prompt, "", displayProblem{false: message}}, expected{[]string{prompt}}},
		{"long", input{long, "", errors.New(message)}, expected{[]string{long}}},
		{"hook", input{long, changed, errors.New(message)}, expected{[]string{long, changed}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			codecs := gent.NewCodecRegistry()
			codec := &displayProblemCodec{}
			require.NoError(t, codecs.Register(displayProblem{}, codec))
			require.NoError(t, codecs.RegisterType("test.audit", 1, displayAudit{}))
			require.NoError(t, codecs.RegisterType("test.summary", 1, displaySummary{}))
			store := newMemoryStore(codecs)
			files := &displayFiles{AttachmentStore: store}
			writer := &memoryRecorder{store: store}
			cfg := &gent.Config{Codecs: codecs, Recorder: writer, AttachmentStore: files}
			if tc.replacement != "" {
				cfg.Hooks = &gent.Hooks{BeforeModelCall: func(_ context.Context,
					event *gent.BeforeModelCallEvent,
				) error {
					event.Request.Messages = []*gent.ModelMessage{
						gent.TextParts(gent.ChatMessageTypeHuman, tc.replacement)}
					return nil
				}}
			}
			loop := displayLoop{failure: tc.failure}
			if tc.name == "provider" {
				loop.audit = []any{displayAudit{"audit reason"}, &displaySummary{"summary reason"}}
			}
			runner := executor.NewRunner(loop, cfg)
			execCtx, err := runner.NewExecutionContext(context.Background(), "inspector")
			require.NoError(t, err)
			defer execCtx.Release()
			writer.claim(execCtx.RunId())
			_, result, err := runner.NewTurn(execCtx, gent.NewTask(gent.TextPart(tc.prompt),
				gent.PDFPart([]byte("first PDF")), gent.PDFPart([]byte("second PDF"))))
			require.NoError(t, err)
			require.Equal(t, gent.ExecutionPaused, result.Status)
			data, ok := store.read(execCtx.RunId())
			require.True(t, ok)
			view, err := store.archive(execCtx.RunId(), data)
			require.NoError(t, err)
			before, err := codecs.Marshal(view)
			require.NoError(t, err)
			display, err := codecs.MarshalRunViewDisplay(view)
			require.NoError(t, err)
			for _, body := range tc.bodies {
				assert.Equal(t, 1, bytes.Count(display, []byte(body)))
			}
			var header struct{ DisplayVersion int }
			require.NoError(t, json.Unmarshal(display, &header))
			assert.Equal(t, 1, header.DisplayVersion)
			after, err := codecs.Marshal(view)
			require.NoError(t, err)
			assert.Equal(t, before, after)
			assert.Equal(t, 0, files.reads)
			// The browser uses this exact replay. The ordinary suites need no output directory.
			dir := os.Getenv("GENT_DISPLAY_TEST_DIR")
			write := func(name string, data []byte) {
				if dir != "" {
					require.NoError(t, os.WriteFile(filepath.Join(dir, name+".json"), data, 0600))
				}
			}
			write(tc.name, display)
			if tc.name != "provider" {
				ordinary, err := json.Marshal(view)
				require.NoError(t, err)
				write(tc.name+"-logical", ordinary)
				return
			}
			codec.fail = true
			unavailable, err := codecs.MarshalRunViewDisplay(view)
			require.NoError(t, err)
			write("unavailable", unavailable)
			assert.Equal(t, 1, bytes.Count(unavailable, []byte(`"unavailable":true`)))
			assert.Equal(t, 0, files.reads)
		})
	}
}
