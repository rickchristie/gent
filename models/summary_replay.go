package models

import (
	"encoding/json"
	"strings"

	"github.com/rickchristie/gent"
)

// An adapter can reuse the original assistant item only on a compatible endpoint.
// Otherwise keep the portable parts, including commentary and complete tool exchanges.
// A request may use a different model even when it uses the same provider.
func (m *Responses) replaySummary(source string, options *gent.CallOptions,
	saved *gent.ProviderContinuation,
) bool {
	if source != options.Model && !(m.Provider() == "openai" &&
		sameGPTFamily(source, options.Model)) {
		return false
	}
	// The summary is stateless. Only encrypted items can carry reasoning independently
	// of the lifetime of a prior response. Keep the complete sequence in provider order.
	reasoning := false
	for _, raw := range saved.Items {
		var item struct {
			Type      string `json:"type"`
			Encrypted string `json:"encrypted_content"`
		}
		if json.Unmarshal(raw, &item) != nil {
			return false
		}
		switch item.Type {
		case "reasoning":
			if item.Encrypted == "" {
				return false
			}
			reasoning = true
		case "message", "function_call":
		default:
			return false
		}
	}
	return reasoning
}

// A dated snapshot and the corresponding alias belong to the same GPT family.
// Keep unknown model names on the exact-match path.
func sameGPTFamily(a, b string) bool {
	family := func(name string) string {
		id, ok := strings.CutPrefix(name, "gpt-")
		if !ok {
			return ""
		}
		version, _, _ := strings.Cut(id, "-")
		if version == "" || strings.Trim(version, "0123456789.") != "" {
			return ""
		}
		return version
	}
	id := family(a)
	return id != "" && id == family(b)
}

func replayChatSummary(source string, options *gent.CallOptions,
	saved *gent.ProviderContinuation,
) bool {
	if source != options.Model || len(saved.Items) != 1 {
		return false
	}
	var item struct {
		Reasoning string            `json:"reasoning"`
		Content   string            `json:"reasoning_content"`
		Thinking  string            `json:"thinking"`
		Details   []json.RawMessage `json:"reasoning_details"`
	}
	return json.Unmarshal(saved.Items[0], &item) == nil &&
		(item.Thinking != "" || item.Content != "" || item.Reasoning != "" || len(item.Details) > 0)
}

func replayGeminiSummary(source string, options *gent.CallOptions,
	saved *gent.ProviderContinuation,
) bool {
	// A continuation token requires its original request and no additional prompt.
	var item geminiContinuation
	return source == options.Model && len(saved.Items) == 1 &&
		json.Unmarshal(saved.Items[0], &item) == nil && item.Token == ""
}

func replayAnthropicSummary(source string, options *gent.CallOptions,
	saved *gent.ProviderContinuation,
) bool {
	// A plain tool call can precede a signed block. Rebuilding it from portable
	// arguments loses native fields such as caller and changes the signed prefix.
	return source == options.Model && len(saved.Items) > 0
}
