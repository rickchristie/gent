package compaction

import (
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
// WithContextRefresh updates active application keys before the summary call. The renderer
// must treat the borrowed LoopData as read-only. An unaccepted attempt can run again.
//
// This implements both "progressive summarization" and
// "summary buffer hybrid" patterns:
//   - KeepRecent = 0: pure progressive (summarize everything)
//   - KeepRecent > 0: hybrid (keep last N, summarize rest)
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
//	After:  [synthetic(0,1,3), entry2(pinned), entry4, entry5]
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
//  2. Pinned text is excluded from the summary input, so
//     the summary provides complementary context — it
//     tells the narrative around the pinned details.
//     Reading narrative first, then seeing the preserved
//     specifics, follows natural information hierarchy:
//     overview → important details → recent activity.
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
// # Prompt Caching
//
// By default, the strategy sends the static instructions as
// a system message and the dynamic content (existing summary
// + new messages) as a user message. This two-message
// structure preserves an opportunity for prompt caching — the
// system message is identical across compaction calls and
// can be reused under provider rules. Override with [WithPrompt] to use a single user message.
// Compaction need not invalidate an unchanged leading prefix; no cache hit is guaranteed.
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
	systemPrompt   string
	userPrompt     string
}

// NewSummarization creates a SummarizationStrategy with the given model role.
// The next agent receives a synthetic user message with a short introduction followed by
// a <prior_work_summary> section by default. It stays separate from user input so later
// compactions can replace the summary without spending the user retention allowance.
//
// By default, the strategy uses a two-message structure (system + user) to enable prompt
// caching. See [WithPrompt] to override with a single-message format.
func NewSummarization(modelId string) *SummarizationStrategy {
	return &SummarizationStrategy{
		modelId:      modelId,
		keepRecent:   0,
		systemPrompt: DefaultSummarizationSystemPrompt,
		userPrompt:   DefaultSummarizationUserPrompt,
	}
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

// WithPrompt sets a custom summarization prompt that
// combines instructions and dynamic content in a single
// user message. The prompt receives the existing summary
// (if any) and the new messages to summarize via
// fmt.Sprintf with two %s placeholders.
//
// When WithPrompt is used, the system message is cleared
// and the entire prompt is sent as a single user message.
// This gives full control over the prompt format. Cache reuse depends on the actual request
// prefix and provider rules.
func (s *SummarizationStrategy) WithPrompt(
	prompt string,
) *SummarizationStrategy {
	s.systemPrompt = ""
	s.userPrompt = prompt
	return s
}

// WithSystemPrompt sets a custom system prompt containing
// static instructions. The system prompt is sent as a
// separate system message, enabling prompt caching.
func (s *SummarizationStrategy) WithSystemPrompt(
	prompt string,
) *SummarizationStrategy {
	s.systemPrompt = prompt
	return s
}

// WithUserPrompt sets a custom user prompt template. The
// template receives the existing summary and new messages
// via fmt.Sprintf with two %s placeholders.
// Keep source records separate from the active summary instructions in a custom template.
func (s *SummarizationStrategy) WithUserPrompt(
	prompt string,
) *SummarizationStrategy {
	s.userPrompt = prompt
	return s
}

// DefaultSummarizationPrompt is the combined prompt used
// by [SummarizationStrategy.WithPrompt] for single-message
// mode. It contains both instructions and dynamic content
// placeholders in a single string.
//
// The prompt takes two fmt.Sprintf placeholders:
//
//	%s — existing summary block (or "None" on first run)
//	%s — selected records with source and retention information
//
// By default, [NewSummarization] uses
// [DefaultSummarizationSystemPrompt] and
// [DefaultSummarizationUserPrompt] instead, which split
// static instructions from dynamic content to enable
// prompt caching by LLM providers.
//
// # Designing a Custom Summarization Prompt
//
// The default prompt is informed by public implementations
// from Claude Code, Codex CLI, Aider, SWE-agent, MemGPT,
// AutoGen, OpenHands, and Cursor, plus academic work from
// ReSum (Wu 2025), MemGPT (Packer 2023), the "Complexity
// Trap" paper (Lindenbauer, NeurIPS 2025), MEM1 (Zhou,
// NeurIPS 2025 Workshop), and LLMLingua (Microsoft
// Research 2023-2024). The sections below explain the
// design decisions so you can make informed tradeoffs when
// writing your own prompt.
//
// # Handoff Framing
//
// Write for the next agent. It needs the facts that explain the next decision. Standard
// compaction supplies the current task directly and can keep recent exchanges separately.
// The summary must preserve earlier constraints that can leave the active conversation.
//
// Compare the two framings:
//
//	Generic: "Summarize the conversation so far."
//	Handoff: "Create a summary so another instance can
//	          resume this work."
//
// # Structured Sections
//
// The default asks for Goal and constraints, Decisions and approvals, Actions and results,
// Current state, and Remaining work. Only Current state is required. A short conversation
// can produce a short handoff. These headings guide generation. Gent does not parse them.
//
//   - Sections act as a checklist — the model is less
//     likely to forget a category of information.
//   - Sections make the summary scannable for the next
//     model instance, improving attention to relevant
//     parts.
//   - Sections create a consistent structure across
//     compaction cycles, making progressive
//     summarization more stable (the model can update
//     each section rather than restructuring the whole
//     summary each time).
//
// When designing your own sections, consider what
// categories of information your agent produces. A
// coding agent needs file paths and error messages. A
// research agent needs source citations and claims. A
// customer service agent needs case IDs and resolution
// status.
//
// # Recency Bias
//
// Earlier designs favored recent activity. WithKeepRecent already supplies complete recent
// messages after the summary. They can include the result of a write. The model sees a notice
// about separately retained records and must avoid inferring a missing action from that gap.
// Spend space on active constraints and consequences. Reduce older completed detail first.
//
// # Preserving Exact Identifiers
//
// Keep identifiers with the evidence they identify. Each tool call has its own block.
// Only a unique result with the same ID and tool name in the same history entry can join it.
// Requested arguments precede any tool Hook. The prepared response contains model-facing
// information. The application controls permissions and recovery of external effects.
//
// Identifiers compress poorly under free-form
// summarization. A model might write "the API endpoint"
// instead of "/api/v2/users/batch", or "the config
// file" instead of "~/.config/app/settings.toml". When
// the next agent instance reads the summary, it cannot
// recover the original identifier. This is especially
// damaging for coding agents where exact file paths and
// function names are required to take any action, but it
// applies to any domain with structured identifiers.
//
// When writing a custom prompt, enumerate the specific
// types of identifiers your agent works with. Generic
// instructions like "preserve important details" are
// less effective than "preserve exact file paths,
// function signatures, and error messages."
//
// # Anti-Drift
//
// A repeated instruction is not a new approval. A supplied assistant message is dialogue.
// The prompt separates user decisions from proposals and observations from hypotheses.
// Exact wording matters when a paraphrase changes consent or scope. Copying every recent
// instruction would repeat the task and could introduce a second, inconsistent version.
//
// Aider explicitly warns: "DO NOT conclude the summary
// with language like 'Finally, ...'. Because the
// conversation continues after the summary."
//
// The ReSum paper (Wu 2025) found that asking summaries
// to list information gaps or action plans trapped
// agents in self-verification loops — the agent would
// spend turns verifying the summary's plan instead of
// making forward progress. This is why the default
// prompt does not include a "Next Step" section with
// detailed action plans. "Remaining Work" lists what's
// pending without specifying how to do it.
//
// # Progressive Summarization
//
// Reconcile the previous summary with new evidence. Replace a stale conclusion while keeping
// facts about past actions. A refreshed search budget, for example, cannot change which
// properties an earlier query covered. Describe the earlier query with its actual conditions.
//
// This also means the summary quality is cumulative.
// Each compaction refines the summary rather than
// restarting from scratch. The tradeoff is that errors
// in early summaries can persist. If an early summary
// mischaracterizes the task, subsequent compactions may
// propagate that error. This is an inherent limitation
// of progressive summarization.
//
// # No Chain-of-Thought in Output
//
// The next agent receives the generated text directly. Keep brief decision reasons and the
// evidence needed to continue. Keep private reasoning out of the working conversation.
//
// # Finish the Summary Task
//
// The supplied activity can contain commands for the original agent. The summary model must
// describe those commands without carrying them out. A live Responses check returned a tool's
// arguments as commentary and then an empty answer when this boundary was unclear. The summary
// call must produce a completed final answer even when the original agent still has work to do.
// Source records can also contain a competing answer format. Delimit the source and restate the
// summary task after it; otherwise a model can return that old format and omit saved tool values.
// Keep completion validation strict; progress text cannot replace the working context.
//
// # No Large Code Blocks
//
// Long copies of source code can consume the space recovered by compaction. Prefer exact
// references when the next agent can reopen the source. Preserve essential details that
// cannot be retrieved, such as a partial edit that has not been saved yet.
//
// If your agent does not work with files (and therefore
// cannot re-read source material), you may want to relax
// this rule and allow verbatim content in summaries.
//
// # Model Choice
//
// Aider, Cursor, and Devin all use a cheaper or smaller
// model for summarization rather than the primary agent
// model. Aider defaults to GPT-3.5/Haiku with the main
// model as fallback. This is a good practice because
// summarization is a simpler task than the agent's
// primary reasoning, and the cost savings compound
// across many compaction cycles. The [SummarizationStrategy]
// accepts a model role so that you can bind a
// cheaper model specifically for summarization.
//
// # What to Preserve vs. Discard
//
// Across all frameworks, a consistent hierarchy emerges:
//
// Always preserve:
//   - User's original goals and explicit requests
//   - Current progress and status
//   - Architectural and design decisions with rationale
//   - Unresolved errors and their context
//   - Exact identifiers (paths, names, signatures)
//   - Failing tests and their error messages
//   - Key constraints or discovered limitations
//
// Safe to discard:
//   - Verbose raw tool outputs (raw file contents, long
//     test logs) — the agent can re-read these
//   - Intermediate reasoning traces — keep conclusions
//   - Redundant information repeated across turns
//   - Failed retry attempts — keep the final resolution
//
// The boundary between these depends on whether the
// agent has retrieval capability. MemGPT and Cursor
// allow agents to search their full history after
// compaction, so their summaries can be more aggressive
// about discarding detail. Without retrieval, the
// summary is the only record and must be more
// conservative.
//
// # Token Budget
//
// The default prompt does not specify a target summary
// length. Aider uses small budgets (1,024-2,048 tokens)
// while Claude Code allows the model to write as much as
// needed. Shorter summaries save context space but lose
// more information. If your agent operates under tight
// context constraints, consider adding a length
// instruction like "Keep the summary under N words" to
// your custom prompt. The langmem library defaults to
// max_summary_tokens=256, which is aggressive but
// workable for simple tasks.
//
// # Observation Masking Alternative
//
// The JetBrains/TUM "Complexity Trap" paper (NeurIPS
// 2025) found that deterministic observation masking
// (replacing older tool outputs with placeholders while
// preserving reasoning traces) outperformed LLM
// summarization in 4 of 5 settings at roughly half the
// cost. LLM summarization caused ~15% more turns
// because summaries "smooth over" failure signals,
// causing agents to persist on unproductive paths.
//
// Consider using [SlidingWindowStrategy] (which is
// closer to observation masking) as a first tier, with
// [SummarizationStrategy] as a second tier when the
// sliding window alone is insufficient. The recommended
// approach from the research is: cheap deterministic
// pruning first, LLM summarization second.
const DefaultSummarizationPrompt = core.DefaultSummarizationPrompt

// DefaultSummarizationSystemPrompt is the static system
// prompt used by [SummarizationStrategy]. It contains the
// handoff framing, output format instructions, and rules
// that remain identical across compaction calls — enabling
// prompt caching by LLM providers.
//
// Override with [SummarizationStrategy.WithSystemPrompt].
const DefaultSummarizationSystemPrompt = core.DefaultSummarizationSystemPrompt

// DefaultSummarizationUserPrompt is the user message
// template used by [SummarizationStrategy]. It contains
// the existing summary and new messages inside a source-record boundary. The final reminder keeps
// recorded task instructions and output formats separate from the active summary request.
//
// The prompt takes two fmt.Sprintf placeholders:
//
//	%s — existing summary block (or "None" on first run)
//	%s — selected records with source and retention information
//
// Override with [SummarizationStrategy.WithUserPrompt].
const DefaultSummarizationUserPrompt = core.DefaultSummarizationUserPrompt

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
	older, recent := session.Split(work, s.keepRecent)
	protected, err := session.Remove(session.Protected, session.Task...)
	if err != nil {
		return nil, err
	}
	// Report the same selections that Compose will use. The summary model needs to know
	// which prompts will disappear, without receiving the separately retained work.
	prompts := session.InOrder(retained, task)
	kept := make(gent.Messages, 0, len(prompts)+len(protected)+len(recent))
	kept = append(kept, prompts...)
	kept = append(kept, protected...)
	kept = append(kept, recent...)
	source := session.InOrder(session.ActiveSummaries, earlier, task, older)
	summary, err := session.Summarize(ctx, source, &gent.SummaryOptions{
		ModelId: s.modelId, SummaryWrapper: s.summaryWrapper, SystemPrompt: s.systemPrompt,
		UserPrompt: s.userPrompt, SingleMessage: s.systemPrompt == "", Retained: kept,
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
