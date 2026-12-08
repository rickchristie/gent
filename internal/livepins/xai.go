// Package livepins identifies model-specific regressions shared by the live tests and release gate.
package livepins

// Keep these exact test IDs when the general provider defaults change. The release review must
// account for every pinned request before any provider starts spending credits.
const (
	XAIStreaming = "grok-4.3"
	XAIReasoning = "grok-4.20-0309-reasoning"
	XAIScenarios = "grok-4.7"
)

// Required returns the models that the provider's regression cases select directly.
func Required(provider string) []string {
	if provider == "xAI" {
		return []string{XAIStreaming, XAIReasoning, XAIScenarios}
	}
	return nil
}
