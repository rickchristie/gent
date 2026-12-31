package models

import (
	"encoding/json"
	"maps"
	"net/http"
	"strings"

	"github.com/rickchristie/gent"
)

const thinkingBindingBeta = "thinking-binding-controls-2026-08-01"

// These Claude families check the preceding system, tools and messages for each signed
// block. Even a valid saved exchange can have a new prefix after a Hook or compaction.
func checksThinkingPrefix(model string) bool {
	for _, name := range []string{
		"claude-haiku-5-5", "claude-sonnet-5-5", "claude-opus-5-5",
		"claude-sonnet-5-6", "claude-opus-5-6", "claude-fable-5-1", "claude-fable-5-2",
		"claude-mythos-5-1", "claude-mythos-5-2",
	} {
		if model == name || strings.HasPrefix(model, name+"-") {
			return true
		}
	}
	return false
}

func hasClaudeThinking(saved *gent.ProviderContinuation) bool {
	for _, item := range saved.Items {
		if claudeThinkingBlock(item) {
			return true
		}
	}
	return false
}

func claudeThinkingBlock(raw json.RawMessage) bool {
	var block struct{ Type string }
	return json.Unmarshal(raw, &block) == nil &&
		(block.Type == "thinking" || block.Type == "redacted_thinking")
}

// The API alone can check which signed blocks still match the effective prefix.
// Send the policy with each replay. New valid blocks can follow an invalidated one.
// Only models with adaptive thinking by default can take this option without changing
// the user's sampling configuration. Never mutate application-owned metadata.
func prepareClaudeThinking(
	messages []*gent.ModelMessage, body map[string]any, headers http.Header,
) {
	if !checksThinkingPrefix(body["model"].(string)) {
		return
	}
	thinking, _ := body["thinking"].(map[string]any)
	if _, explicit := thinking["block_binding"]; explicit {
		headers.Set("Anthropic-Beta", thinkingBindingBeta)
		return
	}
	if body["thinking"] != nil && thinking["type"] != "adaptive" {
		return
	}
	for _, message := range messages {
		if message.Continuation == nil || !hasClaudeThinking(message.Continuation) {
			continue
		}
		if thinking == nil {
			thinking = map[string]any{"type": "adaptive"}
		} else {
			thinking = maps.Clone(thinking)
		}
		thinking["block_binding"] = map[string]any{"prefix_mismatch_behavior": "drop_block"}
		body["thinking"] = thinking
		headers.Set("Anthropic-Beta", thinkingBindingBeta)
		return
	}
}
