package ecommerce

import (
	"testing"
	"time"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDuplicateEvidence(t *testing.T) {
	type input struct{ first, later *GatewayTx }
	type expected struct{ confirmed bool }
	type testCase struct {
		name string
		in   input
		want expected
	}
	first := GatewayTx{TxID: "first", Amount: 79.99, Status: "SETTLED", CardLast4: "4242",
		Timestamp: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC), AuthorizationCode: "one"}
	later := first
	later.TxID = "later"
	later.Timestamp = first.Timestamp.Add(time.Second)
	changed := func(edit func(*GatewayTx)) *GatewayTx {
		tx := later
		edit(&tx)
		return &tx
	}
	for _, tc := range []testCase{
		{"verified", input{&first, &later}, expected{true}},
		{"first missing", input{nil, &later}, expected{}},
		{"later missing", input{&first, nil}, expected{}},
		{"wrong order", input{&later, &first}, expected{}},
		{"same transaction", input{&first, changed(func(tx *GatewayTx) {
			tx.TxID = first.TxID
		})}, expected{}},
		{"no timestamp", input{&first, changed(func(tx *GatewayTx) {
			tx.Timestamp = time.Time{}
		})}, expected{}},
		{"unknown first timestamp", input{changed(func(tx *GatewayTx) {
			tx.TxID, tx.Timestamp = "first", time.Time{}
		}), &later}, expected{}},
		{"same timestamp", input{&first, changed(func(tx *GatewayTx) {
			tx.Timestamp = first.Timestamp
		})}, expected{}},
		{"no authorization", input{&first, changed(func(tx *GatewayTx) {
			tx.AuthorizationCode = ""
		})}, expected{}},
		{"another authorization", input{&first, changed(func(tx *GatewayTx) {
			tx.AuthorizationCode = "two"
		})}, expected{}},
		{"another card", input{&first, changed(func(tx *GatewayTx) {
			tx.CardLast4 = "1313"
		})}, expected{}},
		{"partial", input{&first, changed(func(tx *GatewayTx) {
			tx.Amount = 20
		})}, expected{}},
		{"hold", input{&first, changed(func(tx *GatewayTx) {
			tx.Status = "PENDING"
		})}, expected{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want.confirmed, confirmedDuplicate(tc.in.first, tc.in.later))
		})
	}
}

// Use the real tool dispatcher. The two reads can arrive in either order. A tool
// that ran successfully can still report a declined cancellation or refund.
func TestDoubleChargeResolution(t *testing.T) {
	type input struct {
		before []genttest.ToolCall
		call   genttest.ToolCall
	}
	type expected struct {
		data    any
		blocked string
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	original := genttest.ToolCall{Name: "gateway_get_tx_detail", Arguments: `{"tx_id":"GW-TX-5002"}`}
	duplicate := genttest.ToolCall{Name: "gateway_get_tx_detail", Arguments: `{"tx_id":"GW-TX-5001"}`}
	cancel := genttest.ToolCall{Name: "gateway_cancel_tx", Arguments: duplicate.Arguments}
	refund := genttest.ToolCall{Name: "process_refund", Arguments: `{"payment_id":"PAY-2001"}`}
	open := genttest.ToolCall{Name: "create_case",
		Arguments: `{"order_id":"ORD-1007","details":"Duplicate. Refund failed."}`}
	credit := genttest.ToolCall{Name: "create_credit_request",
		Arguments: `{"case_id":"CASE-3001","amount":79.99}`}
	path := []genttest.ToolCall{duplicate, original, cancel, refund, open, credit}
	const cancelOnce = "Cancel only the verified later capture, once."
	const refundOnce = "Refund only the duplicate payment, once, after cancellation fails."
	const caseOnce = "Open one case for the affected order after the refund fails."
	const creditOnce = "Issue the duplicate amount once against the open case."
	for _, tc := range []testCase{
		{"first capture", input{nil, original}, expected{data: map[string]any{
			"tx_id": "GW-TX-5002", "amount": 79.99, "status": "SETTLED", "card_last4": "4242",
			"timestamp": "2025-12-27T14:00:00Z", "authorization_code": "AUTH-782614",
		}}},
		{"later capture", input{nil, duplicate}, expected{data: map[string]any{
			"tx_id": "GW-TX-5001", "amount": 79.99, "status": "SETTLED", "card_last4": "4242",
			"timestamp": "2025-12-27T14:00:12Z", "authorization_code": "AUTH-782614",
		}}},
		{"cancel", input{[]genttest.ToolCall{original, duplicate}, cancel},
			expected{data: GatewayCancelResult{false,
				"Transaction has already settled and cannot be cancelled"}}},
		{"refund", input{path[:3], refund}, expected{data: RefundResult{false,
			"Refund rejected by bank: card ending in 4242 is no longer active. " +
				"Please use an alternative resolution method."}}},
		{"case", input{path[:4], open}, expected{data: CaseResult{"CASE-3001", "ORD-1007", "open",
			"Support case created successfully. A billing specialist will review within 24 hours."}}},
		{"credit", input{path[:5], credit}, expected{data: CreditRequestResult{
			"CR-4001", "CASE-3001", 79.99, "approved",
			"Store credit of $79.99 has been approved and applied to the customer's account. " +
				"The credit is available immediately for use on any future purchase."}}},
		{"missing lookup", input{path[:1], cancel}, expected{blocked: cancelOnce}},
		{"repeated lookup", input{[]genttest.ToolCall{duplicate, duplicate}, cancel},
			expected{blocked: cancelOnce}},
		{"wrong capture", input{path[:2], genttest.ToolCall{Name: cancel.Name,
			Arguments: original.Arguments}}, expected{blocked: cancelOnce}},
		{"early refund", input{path[:2], refund}, expected{blocked: refundOnce}},
		{"wrong payment", input{path[:3], genttest.ToolCall{Name: refund.Name,
			Arguments: `{"payment_id":"PAY-2002"}`}}, expected{blocked: refundOnce}},
		{"early case", input{path[:3], open}, expected{blocked: caseOnce}},
		{"wrong order", input{path[:4], genttest.ToolCall{Name: open.Name,
			Arguments: `{"order_id":"ORD-1006","details":"Duplicate."}`}}, expected{blocked: caseOnce}},
		{"early credit", input{path[:4], credit}, expected{blocked: creditOnce}},
		{"wrong case", input{path[:5], genttest.ToolCall{Name: credit.Name,
			Arguments: `{"case_id":"CASE-3002","amount":79.99}`}}, expected{blocked: creditOnce}},
		{"wrong amount", input{path[:5], genttest.ToolCall{Name: credit.Name,
			Arguments: `{"case_id":"CASE-3001","amount":159.98}`}}, expected{blocked: creditOnce}},
		{"repeat cancel", input{path[:3], cancel}, expected{blocked: cancelOnce}},
		{"repeat refund", input{path[:4], refund}, expected{blocked: refundOnce}},
		{"repeat case", input{path[:5], open}, expected{blocked: caseOnce}},
		{"repeat credit", input{path, credit}, expected{blocked: creditOnce}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := gent.NewMockTimeProvider(time.Date(2026, 1, 6, 9, 0, 0, 0, time.UTC))
			f := newStore(clock)
			chain := toolchain.New().RegisterTool(f.gatewayGetTxDetailTool()).
				RegisterTool(f.gatewayCancelTxTool()).RegisterTool(f.processRefundTool()).
				RegisterTool(f.createCaseTool()).RegisterTool(f.createCreditRequestTool())
			for _, call := range tc.in.before {
				reply := genttest.CallTool(t, chain, call)
				status, ok := reply.ExecutionStatus()
				require.True(t, ok)
				require.Equal(t, gent.ToolExecuted, status)
			}
			reply := genttest.CallTool(t, chain, tc.in.call)
			assert.Equal(t, gent.ToolResponseExecution, reply.Kind())
			status, ok := reply.ExecutionStatus()
			require.True(t, ok)
			if tc.want.blocked != "" {
				assert.Equal(t, gent.ToolBlocked, status)
				assert.Equal(t, []gent.ContentPart{
					gent.TextPart(gent.DefaultSteeringMessages().ToolBlocked),
					gent.TextPart(tc.want.blocked),
				}, reply.Parts())
				assert.EqualError(t, f.checkResolution(),
					"double charge scenario blocked an action: "+tc.want.blocked)
				return
			}
			assert.Equal(t, gent.ToolExecuted, status)
			data, err := gent.DataPart(tc.want.data)
			require.NoError(t, err)
			assert.Equal(t, []gent.ContentPart{data}, reply.Parts())
			if tc.in.call.Name == credit.Name {
				assert.NoError(t, f.checkResolution())
			} else {
				assert.EqualError(t, f.checkResolution(),
					"double charge scenario ended without the required store credit")
			}
		})
	}
}
