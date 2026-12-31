package ecommerce

import (
	"context"
	"fmt"
	"io"

	"github.com/rickchristie/gent/integrationtest/testutil"
	"github.com/rickchristie/gent/toolchain"
)

// RunDoubleChargeScenario runs the double-charge investigation
// scenario. Expected ~11 iterations with 2 compaction events
// at trigger=5.
func RunDoubleChargeScenario(
	ctx context.Context,
	w io.Writer,
	config testutil.TestConfig,
) error {
	chat := NewChatConfig(config)
	return testutil.RunScenario(ctx, w, config, testutil.ScenarioConfig{
		Name: "ecommerce-double-charge", HeaderTitle: "ECOMMERCE DOUBLE CHARGE SCENARIO",
		CustomerRequest: CustomerRequest, SystemPrompt: chat.SystemPrompt,
		CriticalRules: chat.CriticalRules, MaxIterations: chat.MaxIterations,
		RegisterTools: chat.RegisterTools, PolicySuggester: chat.PolicySuggester,
	})
}

// The automated search test requires a completed resolution in one turn.
// Give explicit permission for that outcome only after verification. Keep the
// interactive chat request separate so the agent can ask the customer first.
const authorizedRequest = CustomerRequest + `

If you verify a duplicate, I authorize you to cancel the duplicate charge only.
If that fails, refund it to my original card. If the refund fails too, please
open a support case and apply $79.99 in store credit instead. Leave the original
charge in place. If you cannot verify the duplicate, stop and tell me what is missing.`

// RunDoubleChargeScenarioSearch runs the authorized one-turn search scenario
// and checks the simulated payment service after the model finishes.
func RunDoubleChargeScenarioSearch(
	ctx context.Context,
	w io.Writer,
	config testutil.TestConfig,
) error {
	config.PinTools = append(
		config.PinTools,
		"search_policy", "get_policy",
	)
	fixture := NewEcommerceFixture(nil, config.Embedder)
	tp := fixture.TimeProvider()

	err := testutil.RunScenario(
		ctx, w, config,
		testutil.ScenarioConfig{
			Name: "ecommerce-double-charge-search",
			HeaderTitle: "ECOMMERCE DOUBLE CHARGE " +
				"SCENARIO (SearchChain)",
			CustomerRequest: authorizedRequest,
			MaxIterations:   25,
			RegisterTools:   fixture.RegisterAllToolsSearch,
			PolicySuggester: fixture.PolicySuggestionPrompt,
			SystemPrompt: fmt.Sprintf(
				`## Task Description

You are a helpful billing support agent for `+
					`TechGear Online Store.
Your role is to assist customers with billing `+
					`inquiries, investigate payment `+
					`issues, and resolve disputes `+
					`following company procedures.

Today is %s (%s).

Always be polite and professional. When handling `+
					`billing issues:
1. Verify the customer's identity
2. Look up the relevant order and payment records
3. Search company guidance policies for the `+
					`correct procedure
4. Follow the resolution steps in order
5. Provide clear updates to the customer at `+
					`each step
6. If automated resolution fails, escalate `+
					`appropriately

Important: Our internal payment records may be `+
					`out of date. Always verify with the `+
					`payment gateway for real-time status.
`, tp.Today(), tp.Weekday()),
			CriticalRules: testutil.CriticalRules(config,
				"Follow the policy steps IN ORDER "+
					"— do not skip steps",
			),
		},
	)
	if err != nil {
		return err
	}
	return fixture.checkResolution()
}

// A fluent final answer can hide a skipped or repeated financial action. Check
// the simulated service after the run, independently of the model's own account.
func (f *EcommerceFixture) checkResolution() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.firstBlocked != "" {
		return fmt.Errorf("double charge scenario blocked an action: %s", f.firstBlocked)
	}
	if !f.credited {
		return fmt.Errorf("double charge scenario ended without the required store credit")
	}
	return nil
}

// RunDoubleChargeScenarioSearchSimpleList runs the
// double-charge scenario using SearchChain with SimpleList
// hint type.
func RunDoubleChargeScenarioSearchSimpleList(
	ctx context.Context,
	w io.Writer,
	config testutil.TestConfig,
) error {
	config.SearchHintType =
		toolchain.SearchHintSimpleList
	return RunDoubleChargeScenarioSearch(
		ctx, w, config,
	)
}
