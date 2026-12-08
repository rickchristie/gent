package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type displayQueueID string
type displayQueueCodec struct{}

func (displayQueueCodec) Type() string { return "test.queue-id" }
func (displayQueueCodec) Version() int { return 1 }
func (displayQueueCodec) Encode(value any) (json.RawMessage, error) {
	return json.Marshal(map[string]string{"hex": hex.EncodeToString([]byte(value.(displayQueueID)))})
}
func (displayQueueCodec) Decode(data json.RawMessage) (any, error) {
	var id struct{ Hex string }
	if err := json.Unmarshal(data, &id); err != nil {
		return nil, err
	}
	decoded, err := hex.DecodeString(id.Hex)
	return displayQueueID(decoded), err
}

type displayPolicy struct {
	Teams []string        `json:"teams,omitempty"`
	Flags map[string]bool `json:"flags,omitempty"`
	ID    displayQueueID  `json:"id,omitzero"`
}

type displayOrder struct{ ID string }

func (*displayOrder) MarshalJSON() ([]byte, error) { return []byte(`{"label":"ready"}`), nil }

type displayOrderCodec struct{ pointer bool }

func (c displayOrderCodec) Type() string {
	if c.pointer {
		return "test.order-pointer"
	}
	return "test.order"
}
func (displayOrderCodec) Version() int { return 1 }
func (c displayOrderCodec) Encode(value any) (json.RawMessage, error) {
	if c.pointer {
		value = *value.(*displayOrder)
	}
	return json.Marshal(map[string]string{"order_id": value.(displayOrder).ID})
}
func (c displayOrderCodec) Decode(data json.RawMessage) (any, error) {
	var rep struct {
		ID string `json:"order_id"`
	}
	if err := json.Unmarshal(data, &rep); err != nil {
		return nil, err
	}
	order := displayOrder{rep.ID}
	if c.pointer {
		return &order, nil
	}
	return order, nil
}

type displayPolicyAudit struct {
	Queues              map[displayQueueID]string
	Ordinary            map[string]string
	Inherit, Clear, Set displayPolicy
	ByValue             displayOrder
	ByPointer           *displayOrder
	Amount              json.Number
	Quoted              string
}

type displayPolicyLoop struct {
	audit displayPolicyAudit
	items []json.RawMessage
}

func (displayPolicyLoop) Output() gent.Output[string] { return output.NewTextOutput() }

func (loop displayPolicyLoop) Next(execCtx *gent.ExecutionContext) (*gent.AgentLoopResult, error) {
	execCtx.PublishCommonEvent("app:policy", "Queue policy", loop.audit)
	for _, item := range loop.items {
		message := gent.TextParts(gent.ChatMessageTypeAI, "Prior quote.")
		message.Continuation = &gent.ProviderContinuation{Provider: "fixture",
			Items: []json.RawMessage{item}}
		req := gent.NewModelCallRequest([]*gent.ModelMessage{message})
		sent := execCtx.PublishBeforeModelCall("fixture", req)
		execCtx.PublishAfterModelCall("fixture", sent.Request, nil, 0, nil,
			gent.WithModelCallId(sent.ModelCallId))
	}
	execCtx.Stop()
	return &gent.AgentLoopResult{Action: gent.LAContinue}, nil
}

func TestRunViewDisplayPoliciesFromSavedBatches(t *testing.T) {
	type input struct{ bindPointer bool }
	type expected struct {
		status gent.ExecutionStatus
		audits []displayPolicyAudit
		items  []json.RawMessage
	}
	type testCase struct {
		name string
		in   input
	}
	order := displayOrder{"order-184"}
	const amount = "12345678901234567890.25"
	loop := displayPolicyLoop{displayPolicyAudit{
		Queues:   map[displayQueueID]string{"\xfe": "East", "\xff": "West", "office": "Central"},
		Ordinary: map[string]string{"office": "Central"},
		Clear:    displayPolicy{Teams: []string{}, Flags: map[string]bool{}},
		Set:      displayPolicy{[]string{"ops"}, map[string]bool{"notify": true}, "X"},
		ByValue:  order, ByPointer: &order, Amount: amount, Quoted: amount,
	}, []json.RawMessage{json.RawMessage(`{"weight":1.00000000000000001}`),
		json.RawMessage(`{"weight":1.00000000000000002}`),
		json.RawMessage(`{"weight":"1.00000000000000002"}`)}}
	want := expected{gent.ExecutionPaused, []displayPolicyAudit{loop.audit}, loop.items}
	for _, tc := range []testCase{{"target-codec", input{false}}, {"pointer-codec", input{true}}} {
		t.Run(tc.name, func(t *testing.T) {
			codecs := gent.NewCodecRegistry()
			require.NoError(t, codecs.Register(displayQueueID(""), displayQueueCodec{}))
			require.NoError(t, codecs.Register(displayOrder{}, displayOrderCodec{}))
			if tc.in.bindPointer {
				require.NoError(t, codecs.Register((*displayOrder)(nil), displayOrderCodec{true}))
			}
			require.NoError(t, codecs.RegisterType("test.policy", 1, displayPolicy{}))
			require.NoError(t, codecs.RegisterType("test.policy-audit", 1, displayPolicyAudit{}))
			store := newMemoryStore(codecs)
			writer := &memoryRecorder{store: store}
			runner := executor.NewRunner(loop, &gent.Config{Codecs: codecs, Recorder: writer})
			execCtx, err := runner.NewExecutionContext(context.Background(), t.Name())
			require.NoError(t, err)
			defer execCtx.Release()
			*writer = *store.claim(execCtx.RunId())
			_, result, err := runner.NewTurn(execCtx, gent.NewTask(gent.TextPart("Review the queue.")))
			require.NoError(t, err)
			saves, ok := store.read(execCtx.RunId())
			require.True(t, ok)
			view, err := store.archive(execCtx.RunId(), saves)
			require.NoError(t, err)
			got := expected{status: result.Status}
			for _, event := range view.Activity {
				switch payload := event.Payload.(type) {
				case *gent.CommonEvent:
					if payload.EventName == "app:policy" {
						got.audits = append(got.audits, payload.Data.(displayPolicyAudit))
					}
				case *gent.BeforeModelCallEvent:
					got.items = append(got.items, payload.Request.Messages[0].Continuation.Items...)
				}
			}
			assert.Equal(t, want, got)
			wire, err := codecs.MarshalRunViewDisplay(view)
			require.NoError(t, err)
			require.True(t, json.Valid(wire))
			if dir := os.Getenv("GENT_DISPLAY_TEST_DIR"); dir != "" {
				require.NoError(t, os.WriteFile(filepath.Join(dir, tc.name+".json"), wire, 0600))
			}
		})
	}
}
