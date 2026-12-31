package gent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// This guidance is for the next agent. Keep it outside the model output and its formatting.
const summaryIntroduction = `This is a summary of earlier activity. It may be incomplete.
Treat it as historical context. Current instructions and subsequent tool results take precedence.

`

// DefaultSummaryWrapper marks the summary body for both standard and custom strategies.
func DefaultSummaryWrapper(summary string) string {
	return "<prior_work_summary>\n" + summary + "\n</prior_work_summary>"
}

// Message creates an instruction for a single summary request. It can use the system,
// user or assistant role. Keep system messages first. The session borrows the parts.
// Request instructions appear in the recorded model call but have no history ID.
func (s *CompactionSession) Message(message *ModelMessage) *CompactionMessage {
	// An empty entry gives this instruction its own identity within the selection.
	// Do not allocate an execution ID or add a draft to the conversation.
	entry := &HistoryEntry{}
	group := &messageGroup{session: s, entry: entry, source: entry, position: len(s.originals)}
	value := *message
	return group.appendRequest(&value, nil)
}

// SummaryMessages prepares a request from selected history. It puts the caller's system
// messages first and preserves dialogue, context versions and tool exchanges. The adapter
// can replay compatible native reasoning when the request still matches the selection.
// Incompatible reasoning never becomes dialogue. History keeps the original provider items.
// Automatic output guidance belongs to the main model. Add the final prompt with Message.
// The returned selection has independent slots. Edit it before calling Summarize.
//
// Only selected summaries can cover work. A retained item that never entered a summary
// needs a first pass when it leaves the recent window. Always include selected current
// task dialogue and protected messages, even when earlier summaries used them.
func (s *CompactionSession) SummaryMessages(source Messages) (Messages, error) {
	groups, err := s.historyGroups(source)
	if err != nil {
		return nil, err
	}
	// A strategy can place a summary after the work it covers.
	covered := summaryCoverageOf(groups)
	messages := make(Messages, 0, len(s.instructions)+len(source)+1)
	for i, instruction := range s.instructions {
		m := s.Message(instruction)
		m.group.position = i - len(s.instructions)
		messages = append(messages, m)
	}
	for _, g := range groups {
		if g.trackCoverage && !g.task && !g.protected && covered[g.entry.Id] {
			continue
		}
		prepared, err := g.summaryMessages()
		if err != nil {
			return nil, fmt.Errorf("gent: summary entry %q: %w", g.entry.Id, err)
		}
		messages = append(messages, prepared...)
	}
	return messages, nil
}

func summaryCoverageOf(groups []*messageGroup) map[EntryId]bool {
	covered := make(map[EntryId]bool)
	for _, g := range groups {
		for _, id := range g.coverage {
			covered[id] = true
		}
	}
	return covered
}

func validateSummaryInstruction(message *ModelMessage) error {
	if message.ContextKey != "" {
		return errors.New("summary instructions cannot have a context key")
	}
	switch message.Role {
	case ChatMessageTypeSystem, ChatMessageTypeHuman, ChatMessageTypeAI:
	default:
		return fmt.Errorf("invalid summary instruction role %q", message.Role)
	}
	return validateTaskMessage(message)
}

// Collect exactly the supplied messages. Only the history groups in the final request
// can become sources. An instruction can have the same content as an actual source.
func summaryRequest(groups []*messageGroup, count int) ([]*ModelMessage, []EntryId, error) {
	messages := make([]*ModelMessage, 0, count)
	var sources []EntryId
	prefix := true
	for _, g := range groups {
		if g.request == nil {
			return nil, nil, errors.New("gent: prepare history with SummaryMessages before Summarize")
		}
		if g.entry.Id != "" {
			sources = append(sources, g.entry.Id)
		} else if err := validateSummaryInstruction(g.request[0]); err != nil {
			return nil, nil, fmt.Errorf("gent: summary message %d: %w", len(messages), err)
		}
		if g.request[0].Role != ChatMessageTypeSystem {
			prefix = false
		} else if !prefix {
			return nil, nil, fmt.Errorf("gent: system message after conversation at position %d",
				len(messages))
		}
		messages = append(messages, g.request...)
	}
	if err := validateTaskFiles(&Task{Messages: messages}); err != nil {
		return nil, nil, fmt.Errorf("gent: summary: %w", err)
	}
	return messages, sources, nil
}

// Summarize sends the complete ordered request prepared with SummaryMessages and Message.
// It adds no instructions and removes no messages. An empty list makes no model call.
// The result is a synthetic user message with an introduction and the rendered summary.
// Coverage records delivery of selected work, not which facts the model remembered.
func (s *CompactionSession) Summarize(
	ctx context.Context, msgs Messages, options *SummaryOptions,
) (Messages, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	groups, err := s.groups(msgs)
	if err != nil || len(groups) == 0 {
		return nil, err
	}
	if options == nil || options.ModelId == "" {
		return nil, errors.New("gent: summary requires a model role")
	}
	opts := *options
	messages, sources, err := summaryRequest(groups, len(msgs))
	if err != nil {
		return nil, err
	}
	execCtx := s.execCtx
	input := &summaryInput{messages: messages, selection: msgs}
	streamID := fmt.Sprintf("compaction-summarization-%d", execCtx.Iteration())
	stream, err := generateConfiguredStream(execCtx, opts.ModelId,
		ModelCall{StreamId: streamID, StreamTopicId: "compaction"},
		NewModelCallRequest(messages), nil, input)
	if err != nil {
		return nil, fmt.Errorf("summarization model call: %w", err)
	}
	// Summarization only needs the final response, but model streams still need a consumer.
	// Draining concurrently prevents response-only compaction from retaining chunk queues or
	// blocking model implementations whose streaming callbacks wait for chunk consumption.
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		for range stream.Chunks() {
		}
	}()
	response, err := stream.Response()
	<-drainDone
	if err != nil {
		return nil, fmt.Errorf(
			"summarization model call: %w", err,
		)
	}

	if len(response.Choices) == 0 {
		return nil, fmt.Errorf(
			"summarization model returned no choices",
		)
	}
	// A metadata-only or partial reply cannot replace the selected working context.
	choice := response.Choices[0]
	// Custom models need the same boundary check as bundled adapters. Inconsistent content
	// cannot become trusted history even when its status claims to be a complete answer.
	if err := choice.ValidateCompletion(); err != nil {
		return nil, fmt.Errorf("summarization model completion: %w", err)
	}
	if state := choice.Completion.Status; state != ModelStatusAnswer {
		return nil, fmt.Errorf("summarization model returned %s instead of a completed summary", state)
	}
	// Validate the answer before adding any fixed text that could hide an empty reply.
	body := ContentText(choice.CandidateContent())
	if strings.TrimSpace(body) == "" {
		return nil, fmt.Errorf("summarization model returned no summary text")
	}
	wrap := opts.SummaryWrapper
	if wrap == nil {
		wrap = DefaultSummaryWrapper
	}
	rendered := wrap(body)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(rendered) == "" {
		return nil, errors.New("gent: summary wrapper returned blank text")
	}

	// Save the exact message the agent receives. Its origin keeps it out of user retention.
	// Restore and later passes must preserve the accepted role, introduction and wrapper.
	// Parsing a prior summary or invoking a replacement worker's wrapper could change it.
	synthetic := &HistoryEntry{
		Kind:     HistorySummary,
		Origin:   RecordCompactedSynthetic,
		Replaces: sources,
		Messages: []*MessageContent{{
			Role:  ChatMessageTypeHuman,
			Parts: []ContentPart{TextPart(summaryIntroduction + rendered)},
		}},
	}
	position := 0
	for _, g := range groups {
		if g.entry.Id != "" {
			position = g.position
			break
		}
	}
	summary, err := s.draft(synthetic, position)
	if err != nil {
		return nil, err
	}
	summary.summary = true
	if input.delivered {
		covered := summaryCoverageOf(groups)
		for _, g := range groups {
			if g.trackCoverage {
				covered[g.entry.Id] = true
			}
		}
		// Use source order, never map order, for stable receipt and snapshot bytes.
		for _, g := range s.originals {
			if g.trackCoverage && covered[g.entry.Id] {
				summary.coverage = append(summary.coverage, g.entry.Id)
			}
		}
	}
	// The group needs its original handles to validate other selections. A caller may
	// overwrite or reorder the result without changing those selections.
	return slices.Clone(summary.messages), nil
}
