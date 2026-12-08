package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/executor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type displayLabel string

func (*displayLabel) MarshalJSON() ([]byte, error) { return []byte(`"summary only"`), nil }

type displayPointerProblem struct{ Detail string }

func (p *displayPointerProblem) Error() string {
	if p == nil {
		panic("error message requires a receiver")
	}
	return p.Detail
}

type displayPointerCodec struct{}

func (displayPointerCodec) Type() string { return "test.pointer-problem" }
func (displayPointerCodec) Version() int { return 1 }
func (displayPointerCodec) Encode(any) (json.RawMessage, error) {
	return json.RawMessage(`{"kind":"empty"}`), nil
}
func (displayPointerCodec) Decode(json.RawMessage) (any, error) {
	return (*displayPointerProblem)(nil), nil
}

type displayPhase uint8

type displayPhaseCodec struct{ failKey bool }

func (*displayPhaseCodec) Type() string { return "test.phase" }
func (*displayPhaseCodec) Version() int { return 1 }
func (c *displayPhaseCodec) Encode(value any) (json.RawMessage, error) {
	switch value.(displayPhase) {
	case 1:
		return json.RawMessage(`"queued"`), nil
	case 2:
		return json.RawMessage(`"sent"`), nil
	case 3:
		if c.failKey {
			// A later diagnostic can be larger than the limit used to store this map key.
			return nil, errors.New(strings.Repeat("phase label unavailable. ", 3000))
		}
		return json.RawMessage(`"closed"`), nil
	default:
		return nil, errors.New("unknown phase")
	}
}
func (*displayPhaseCodec) Decode(data json.RawMessage) (any, error) {
	switch string(data) {
	case `"queued"`:
		return displayPhase(1), nil
	case `"sent"`:
		return displayPhase(2), nil
	case `"closed"`:
		return displayPhase(3), nil
	default:
		return nil, errors.New("unknown saved phase")
	}
}

type displayAuditFields struct {
	Tracking string `json:"-"`
	Action   string
	Problem  displayProblem
	Checks   []map[displayPhase]displayProblem
}

type displayPhaseList struct {
	First displayPhase
	Steps []displayPhase
	Bytes []byte
}

// The browser opens these documents through the same one-call endpoint as the example. Read
// each value back from accepted batches before testing how an operator sees it.
func TestRunViewDisplayValuesFromSavedBatches(t *testing.T) {
	ctx := context.Background()
	prior := func(parts []gent.ContentPart, item string) *gent.ModelMessage {
		return &gent.ModelMessage{Role: gent.ChatMessageTypeAI, Parts: parts,
			Continuation: &gent.ProviderContinuation{Provider: "fixture",
				Items: []json.RawMessage{json.RawMessage(item)}}}
	}
	task := gent.NewTask(gent.TextPart("Review this order."))
	task.Messages = append([]*gent.ModelMessage{
		prior(nil, `{"id":"native-1"}`), prior([]gent.ContentPart{}, `{"id":"native-2"}`),
	}, task.Messages...)
	label := displayLabel("approved")
	data := []any{&label, displayPhaseList{1, []displayPhase{1, 2}, []byte{1, 2}},
		displayAuditFields{"trace-184", "check order", displayProblem{false: "offline"},
			[]map[displayPhase]displayProblem{{3: nil}}}}
	type input struct{ failure error }
	type expected struct {
		status gent.ExecutionStatus
		data   []any
	}
	want := expected{gent.ExecutionPaused, data}
	type testCase struct {
		name string
		in   input
	}
	cases := []testCase{{"typed-nil", input{displayProblem(nil)}},
		{"nil-pointer", input{(*displayPointerProblem)(nil)}}, {"success", input{nil}}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			codecs := gent.NewCodecRegistry(gent.WithCodecLimits(gent.CodecLimits{
				MaxEncodedBytes: 64 << 10,
			}))
			problem, phase := &displayProblemCodec{}, &displayPhaseCodec{}
			require.NoError(t, codecs.Register(displayProblem{}, problem))
			require.NoError(t, codecs.Register((*displayPointerProblem)(nil), displayPointerCodec{}))
			require.NoError(t, codecs.Register(displayPhase(0), phase))
			require.NoError(t, codecs.RegisterType("test.label", 1, displayLabel("")))
			require.NoError(t, codecs.RegisterType("test.audit-fields", 1, displayAuditFields{}))
			require.NoError(t, codecs.RegisterType("test.phase-list", 1, displayPhaseList{}))
			store := newMemoryStore(codecs)
			writer := &memoryRecorder{store: store}
			runner := executor.NewRunner(displayLoop{tc.in.failure, data},
				&gent.Config{Codecs: codecs, Recorder: writer})
			execCtx, err := runner.NewExecutionContext(ctx, t.Name())
			require.NoError(t, err)
			defer execCtx.Release()
			*writer = *store.claim(execCtx.RunId())
			_, result, err := runner.NewTurn(execCtx, task)
			require.NoError(t, err)
			require.Equal(t, want.status, result.Status)
			saves, ok := store.read(execCtx.RunId())
			require.True(t, ok)
			view, err := store.archive(execCtx.RunId(), saves)
			require.NoError(t, err)
			var messages []*gent.MessageContent
			for _, entry := range view.History.Entries {
				messages = append(messages, entry.Messages...)
			}
			require.Len(t, messages, len(task.Messages))
			assert.Equal(t, task.Messages[0].Parts, messages[0].Parts)
			assert.Equal(t, task.Messages[1].Parts, messages[1].Parts)
			assert.Equal(t, task.Messages[0].Continuation, messages[0].Continuation)
			assert.Equal(t, task.Messages[1].Continuation, messages[1].Continuation)
			assert.Equal(t, task.Messages[2].Parts, messages[2].Parts)
			var events []any
			var failures []error
			for _, event := range view.Activity {
				switch payload := event.Payload.(type) {
				case *gent.CommonEvent:
					if payload.EventName == "app:audit" {
						events = append(events, payload.Data)
					}
				case *gent.AfterModelCallEvent:
					failures = append(failures, payload.Error)
				}
			}
			assert.Equal(t, []any{want.data}, events)
			assert.Equal(t, []error{tc.in.failure}, failures)
			for _, name := range []string{tc.name, tc.name + "-unavailable"} {
				wire, err := codecs.MarshalRunViewDisplay(view)
				require.NoError(t, err)
				require.True(t, json.Valid(wire))
				if dir := os.Getenv("GENT_DISPLAY_TEST_DIR"); dir != "" {
					require.NoError(t, os.WriteFile(filepath.Join(dir, name+".json"), wire, 0600))
				}
				if tc.name != "typed-nil" {
					break
				}
				problem.fail, phase.failKey = true, true
			}
		})
	}
}
