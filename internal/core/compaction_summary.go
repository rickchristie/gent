package gent

import (
	"context"
	"errors"
	"fmt"
	"reflect"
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

// Summarize sends the selected context through the managed model path. The result is
// a synthetic user message with an introduction and the rendered summary. The summary
// covers work delivered in this call and work represented by its selected predecessors.
// Keep user prompts and required context explicit on each pass.
func (s *CompactionSession) Summarize(
	ctx context.Context, msgs Messages, options *SummaryOptions,
) (Messages, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	groups, err := s.groups(msgs)
	if err != nil {
		return nil, err
	}
	if len(groups) == 0 {
		return nil, nil
	}
	if options == nil || options.ModelId == "" {
		return nil, errors.New("gent: summary requires a model role")
	}
	opts := *options
	if opts.SystemPrompt == "" && !opts.SingleMessage {
		opts.SystemPrompt = DefaultSummarizationSystemPrompt
	}
	if opts.UserPrompt == "" {
		opts.UserPrompt = DefaultSummarizationUserPrompt
	}

	var existingSummaries, toSummarize []*messageGroup
	covered := map[EntryId]bool{}
	for _, g := range groups {
		if g.summary {
			existingSummaries = append(existingSummaries, g)
			for _, id := range g.coverage {
				covered[id] = true
			}
		}
	}
	var sources []EntryId
	for _, g := range groups {
		if g.work && !g.task && covered[g.entry.Id] {
			continue
		}
		if !g.summary {
			toSummarize = append(toSummarize, g)
		}
		if g.work {
			covered[g.entry.Id] = true
		}
		sources = append(sources, g.entry.Id)
	}
	retained, err := s.summaryRetention(opts.Retained)
	if err != nil {
		return nil, err
	}
	execCtx := s.execCtx
	// Keep previous summaries separate from the new source material.
	existingText := ""
	if len(existingSummaries) > 0 {
		existingText = "## Existing Summary\n\n" +
			summaryText(existingSummaries, retained)
	} else {
		existingText = "## Existing Summary\n\n" +
			"None (first compaction)."
	}

	newMessages := summaryText(toSummarize, retained)
	if hasSeparateRecords(retained) {
		newMessages = "Other records are retained separately. Their contents are not shown here.\n\n" +
			newMessages
	}
	var instructionAttachments []*ModelMessage
	if prefix := execCtx.Instructions(); len(prefix) != 0 {
		instructions := &HistoryEntry{}
		for _, message := range prefix {
			instructions.Messages = append(instructions.Messages, &MessageContent{Role: message.Role,
				Parts: message.Parts})
		}
		newMessages = "## Current System Instructions (read-only context)\n\n" +
			extractText(instructions) + "\n\n" + newMessages
		// The text projection cannot carry structured data or media. Supply those parts through
		// the same native path as covered activity, with an explicit read-only system source.
		instructionAttachments = summaryEntryAttachments(instructions, "read-only system instructions")
	}
	userText := fmt.Sprintf(opts.UserPrompt, existingText, newMessages)
	// A format string can skip or truncate an argument. It must carry both inputs
	// intact before the summary can replace them.
	if !strings.Contains(userText, existingText) || !strings.Contains(userText, newMessages) {
		return nil, errors.New("gent: summary template must include both complete source blocks")
	}

	var messages []*ModelMessage
	if !opts.SingleMessage {
		messages = append(messages, TextParts(ChatMessageTypeSystem, opts.SystemPrompt))
	}
	messages = append(messages, TextParts(ChatMessageTypeHuman, userText))
	messages = append(messages, instructionAttachments...)
	messages = append(messages, summaryAttachments(toSummarize)...)
	// A Hook can replace or remove the supplied context. Never credit a changed or
	// unobserved request with coverage that could suppress evidence on a later pass.
	delivered := false
	observe := func(effective *ModelCallRequest) {
		delivered = reflect.DeepEqual(effective.Messages, messages)
	}
	streamID := fmt.Sprintf("compaction-summarization-%d", execCtx.Iteration())
	stream, err := generateConfiguredStream(execCtx, opts.ModelId,
		ModelCall{StreamId: streamID, StreamTopicId: "compaction"},
		NewModelCallRequest(messages), nil, observe)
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
	synthetic := &HistoryEntry{
		Kind:     HistorySummary,
		Origin:   RecordCompactedSynthetic,
		Replaces: sources,
		Messages: []*MessageContent{{
			Role:  ChatMessageTypeHuman,
			Parts: []ContentPart{TextPart(summaryIntroduction + rendered)},
		}},
	}
	summary, err := s.draft(synthetic, groups[0].position)
	if err != nil {
		return nil, err
	}
	summary.summary = true
	if delivered {
		// Use source order, never map order, for stable receipt and snapshot bytes.
		for _, g := range s.originals {
			if g.work && covered[g.entry.Id] {
				summary.coverage = append(summary.coverage, g.entry.Id)
			}
		}
	}
	// The group needs its original handles to validate other selections. A caller may
	// overwrite or reorder the result without changing those selections.
	return slices.Clone(summary.messages), nil
}
