package compaction

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/rickchristie/gent"
	core "github.com/rickchristie/gent/internal/core"
)

// SummarizationStrategy summarizes older work and keeps the current task verbatim,
// including caller-supplied assistant messages. Only earlier user messages use the retention
// allowance. Continue keeps the same task. Each active key needs a registered renderer.
// WithContextRefresh prepares the next main request. The summary sees the original
// conversation with its existing context versions. The renderer must treat the borrowed
// LoopData as read-only. An unaccepted attempt can run again.
//
// Each pass combines the previous active summary with older work. WithKeepRecent(0)
// summarizes all eligible work. A positive value sets aside that many recent groups.
// Protected messages enter the summary in place and also reach the main model verbatim.
// Send the earlier user prompts to the summary model before the retention cutoff
// takes effect. Otherwise, omitting a correction could make an obsolete decision look current.
// The next main call receives only the retained earlier prompts alongside the current task.
// One rolling summary can still grow. The user allowance does not bound the model request.
//
// Pinned entries (importance score >=
// ImportanceScorePinned), other than eligible user input, remain unchanged,
// regardless of their position.
//
// # Result Ordering
//
// Retained earlier prompts, task messages and refreshed context keep their relative order.
// One omission notice marks missing earlier user input when needed.
//
//	[context and user messages...] → [summary] → [protected...] → [recent work...]
//
// This ordering cannot preserve the original chronological
// positions of pinned entries. Summarization collapses
// multiple entries into one summary entry, so
// pinned entries that were interspersed among the
// summarized entries lose their original neighbors.
//
// For example, with keepRecent=2 and entry 2 pinned:
//
//	Before: [entry0, entry1, entry2(pinned), entry3, entry4, entry5]
//	After:  [synthetic(0,1,2,3), entry2(pinned), entry4, entry5]
//
// Neither [synthetic, pinned, ...] nor [pinned, synthetic, ...]
// is chronologically correct — the summary covers events
// from both before and after the pinned entry. No linear
// ordering can faithfully represent this. The only
// theoretically correct approach would be to split the
// summary around each pinned entry (one summary for
// [0,1], then pinned 2, then another summary for [3]),
// but this requires multiple model calls per compaction
// and adds significant complexity for marginal benefit.
//
// Given that no ordering is perfect, [synthetic, pinned,
// toKeep] is chosen because it produces the best agent
// loop context. This is a design tradeoff, not a measured quality guarantee:
//
//  1. Context before detail. The synthetic summary
//     establishes what the agent has been doing — the
//     task, progress, and decisions made. When the LLM
//     then encounters pinned entries, it can interpret
//     them in context. Without that background, pinned
//     entries appear in a vacuum ("API returns 429
//     for batch > 100" is less useful without knowing the
//     agent is building a batch pipeline).
//
//  2. The summary model can use a pinned decision to explain work that follows it.
//     The next agent still receives the original evidence, even if the summary
//     omits a detail or reports it incorrectly.
//
//  3. Recency matters most. Recent entries (toKeep)
//     are placed last where LLMs attend to them most
//     strongly. Both orderings achieve this, but
//     [pinned, synthetic, toKeep] pushes the summary
//     into the middle which is the lowest-attention zone
//     for large contexts.
//
//  4. Scales with pinned count. With many pinned
//     entries (5-10), [pinned, synthetic, toKeep]
//     front-loads a large block of decontextualized
//     detail before any framing. This gets worse as
//     pinned count grows.
//
// Note: [SlidingWindowStrategy] does not have this
// limitation — it preserves relative ordering because it
// only drops entries without merging them.
//
// # Multi-Modal Handling
//
// Covered text, tool identities and results, and attributed media are passed to the summary model.
// The summary is text. Keep a required or pinned non-user entry when its original media must remain
// in the next main call. Compaction never removes the original media from the accepted archive.
//
// # Model Usage
//
// The strategy calls the registered model to generate
// summaries. Token usage from these calls is tracked in the
// ExecutionContext's stats (via the model's standard event
// publishing). The summarization prompt can be customized.
//
// # Summary request
//
// Gent starts with the task's system messages. It excludes only recent work from
// the active conversation and appends one user request for a handoff. It preserves prior
// summaries and versioned application messages in place. A shared prefix can help prompt
// caching. The provider determines reuse. Automatic output instructions, response schemas
// and callable tools belong to the main agent. If the caller's system rules conflict with
// summarization, adjust them or edit the prepared request in a custom strategy.
// Gent checks for a complete, nonblank answer. The requested headings are writing guidance.
// A summary cannot prove that a user approved an action or that a tool had an external effect.
// Compare the summary with the archived sources when evaluating a model. Measure retained
// constraints and correct tool outcomes separately from summary length. Gent sets no summary
// length target and makes no quality guarantee for a particular model.
//
// # Example
//
//	strategy := compaction.NewSummarization("summary").WithKeepRecent(5)
type SummarizationStrategy struct {
	userRetention  *gent.RetentionPolicy
	refresh        map[string]refreshBinding
	modelId        string
	summaryWrapper func(string) string
	keepRecent     int
	prompt         string
}

// NewSummarization creates a SummarizationStrategy with the given model role.
// The next agent receives a synthetic user message with a short introduction followed by
// a <prior_work_summary> section by default. It stays separate from user input so later
// compactions can replace the summary without spending the user retention allowance.
func NewSummarization(modelId string) *SummarizationStrategy {
	return &SummarizationStrategy{modelId: modelId, prompt: DefaultSummarizationPrompt}
}

// DefaultSummaryWrapper puts the summary inside a <prior_work_summary> section.
func DefaultSummaryWrapper(summary string) string {
	return core.DefaultSummaryWrapper(summary)
}

// WithSummaryWrapper wraps the complete summary before Gent adds the historical context
// introduction. Return summary unchanged to omit the tags. Preserve the information in
// the summary. A blank result stops compaction. Configure the strategy before use and supply
// a deterministic function safe for concurrent calls. Recovery reuses the accepted text.
func (s *SummarizationStrategy) WithSummaryWrapper(
	wrap func(summary string) string,
) *SummarizationStrategy {
	if wrap == nil {
		panic("gent: nil summary wrapper")
	}
	s.summaryWrapper = wrap
	return s
}

// WithKeepRecent sets the number of recent entries to
// preserve without summarization. Default is 0 (pure
// progressive summarization).
func (s *SummarizationStrategy) WithKeepRecent(
	n int,
) *SummarizationStrategy {
	s.keepRecent = n
	return s
}

// WithPrompt sets the final user message that this strategy appends to the prepared
// conversation. It treats percent signs literally.
// An empty string restores [DefaultSummarizationPrompt].
func (s *SummarizationStrategy) WithPrompt(prompt string) *SummarizationStrategy {
	s.prompt = cmp.Or(prompt, DefaultSummarizationPrompt)
	return s
}

// WithUserMessageRetention sets the allowance for earlier turns' user input. The default
// keeps up to 32 KiB of complete messages. The current task stays outside this allowance.
// Configure the strategy before sharing it.
func (s *SummarizationStrategy) WithUserMessageRetention(
	policy *gent.RetentionPolicy,
) *SummarizationStrategy {
	s.userRetention = policy
	return s
}

type refreshBinding struct {
	render gent.ContextRefresh
	limit  int
}

// WithContextRefresh registers a renderer for one text-only application message. An optional
// byte limit applies to that block alone. Zero means no limit. Invalid registration panics.
// Each pass renders the latest active value once per key in task order. An unchanged value
// keeps its version. Missing renderers, blank text and oversized results fail the attempt
// before the summary call. An accepted replacement and its summary restore together.
func (s *SummarizationStrategy) WithContextRefresh(
	key string, render gent.ContextRefresh, maxBytes ...int,
) *SummarizationStrategy {
	if strings.TrimSpace(key) == "" || !utf8.ValidString(key) || render == nil ||
		len(maxBytes) > 1 || len(maxBytes) == 1 && maxBytes[0] < 0 {
		panic(fmt.Sprintf("gent: invalid refresh configuration for %q", key))
	}
	if s.refresh == nil {
		s.refresh = make(map[string]refreshBinding)
	}
	if _, found := s.refresh[key]; found {
		panic(fmt.Sprintf("gent: duplicate context key %q", key))
	}
	binding := refreshBinding{render: render}
	if len(maxBytes) > 0 {
		binding.limit = maxBytes[0]
	}
	s.refresh[key] = binding
	return s
}

// Compact uses only public operations. Applications can copy this selection policy and
// change the order, choose different groups or use more than one summary.
func (s *SummarizationStrategy) Compact(
	ctx context.Context, session *gent.CompactionSession,
) (*gent.CompactionPlan, error) {
	if s.keepRecent < 0 {
		return nil, fmt.Errorf("gent: negative recent window %d", s.keepRecent)
	}
	// Validate the next main request before spending a model call on the summary.
	task, err := s.refreshTask(ctx, session)
	if err != nil {
		return nil, err
	}
	earlier, err := session.Remove(session.Users, session.Task...)
	if err != nil {
		return nil, err
	}
	retained, err := session.Retain(earlier, s.userRetention)
	if err != nil {
		return nil, err
	}
	// The complete task goes to both models, even if it includes assistant dialogue.
	work, err := session.Remove(session.Work, session.Task...)
	if err != nil {
		return nil, err
	}
	_, recent := session.Split(work, s.keepRecent)
	protected, err := session.Remove(session.Protected, session.Task...)
	if err != nil {
		return nil, err
	}

	// Keep protected groups in their original positions. Only the next main call uses
	// the refresh. Skip the model call when the entire conversation is recent work.
	source, err := session.Remove(session.Active, recent...)
	if err != nil {
		return nil, err
	}
	prompts := session.InOrder(retained, task)
	if len(source) == 0 {
		return session.Compose(prompts, protected, recent)
	}
	messages, err := session.SummaryMessages(source)
	if err != nil {
		return nil, err
	}
	messages = append(messages, session.Message(gent.TextParts(gent.ChatMessageTypeHuman, s.prompt)))
	summary, err := session.Summarize(ctx, messages, &gent.SummaryOptions{
		ModelId: s.modelId, SummaryWrapper: s.summaryWrapper,
	})
	if err != nil {
		return nil, err
	}
	return session.Compose(prompts, summary, protected, recent)
}

func (s *SummarizationStrategy) refreshTask(
	ctx context.Context, session *gent.CompactionSession,
) (gent.Messages, error) {
	result := make(gent.Messages, 0, len(session.Task))
	for _, msg := range session.Task {
		key := msg.ContextKey()
		if key == "" {
			result = append(result, msg)
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		binding, ok := s.refresh[key]
		if !ok {
			return nil, fmt.Errorf("gent: no renderer for context key %q", key)
		}
		out, err := binding.render(ctx, &gent.ContextRefreshInput{Key: key,
			CurrentText: gent.ContentText(msg.Parts()), Data: session.LoopData(),
			Info: session.Info, MaxBytes: binding.limit})
		if err != nil {
			return nil, fmt.Errorf("gent: refresh context %q: %w", key, err)
		}
		if out == nil {
			return nil, fmt.Errorf("gent: refresh context %q returned no result", key)
		}
		next, err := session.Replace(gent.Messages{msg}, msg, out.Parts...)
		if err != nil {
			return nil, fmt.Errorf("gent: refresh context %q: %w", key, err)
		}
		if n := len(gent.ContentText(next[0].Parts())); binding.limit > 0 && n > binding.limit {
			return nil, fmt.Errorf("gent: context %q needs %d bytes, limit %d", key, n, binding.limit)
		}
		result = append(result, next...)
	}
	return result, nil
}
