package examples

import (
	"context"
	"fmt"
	"slices"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/compaction"
)

// docs:start refresh-task
const progressKey = "review:progress"

func reviewTask(data *LoopData) (*gent.Task, error) {
	memory := gent.TextParts(gent.ChatMessageTypeHuman, progressText(data))
	question := gent.TextParts(gent.ChatMessageTypeHuman, "Check the next file.")
	task := &gent.Task{
		Instructions: []*gent.ModelMessage{
			gent.TextParts(gent.ChatMessageTypeSystem, "Report the number of checked files."),
		},
		Messages: []*gent.ModelMessage{memory.WithContextKey(progressKey), question},
	}
	if err := task.SetInitialLoopData(data); err != nil {
		return nil, err
	}
	return task, nil
}

func progressText(data *LoopData) string {
	return fmt.Sprintf("Files checked: %d", data.Files)
}

// docs:end refresh-task

// docs:start refresh-renderer
func refreshProgress(_ context.Context, in *gent.ContextRefreshInput) (
	*gent.ContextRefreshResult, error,
) {
	data, ok := in.Data.(*LoopData)
	if !ok {
		return nil, fmt.Errorf("review: expected *LoopData, got %T", in.Data)
	}
	return &gent.ContextRefreshResult{
		Parts: []gent.ContentPart{gent.TextPart(progressText(data))},
	}, nil
}

// docs:end refresh-renderer

// docs:start refresh-config
func compactReview(cfg *gent.Config) {
	cfg.CompactionTrigger = compaction.NewStatThresholdTrigger().
		OnCounter(gent.SCIterations, 1)
	cfg.CompactionStrategy = compaction.NewSummarization("summary").
		WithContextRefresh(progressKey, refreshProgress)
}

// docs:end refresh-config

// docs:start custom-summary
type ReviewStrategy struct {
	Recent  int
	Summary *gent.SummaryOptions
}

func (strategy *ReviewStrategy) Compact(
	ctx context.Context, s *gent.CompactionSession,
) (*gent.CompactionPlan, error) {
	memory, ok := s.GetLatest(s.Task, progressKey)
	if !ok {
		return nil, fmt.Errorf("review: missing %q", progressKey)
	}
	data, ok := s.LoopData().(*LoopData)
	if !ok {
		return nil, fmt.Errorf("review: expected *LoopData, got %T", s.LoopData())
	}
	task, err := s.Replace(s.Task, memory, gent.TextPart(progressText(data)))
	if err != nil {
		return nil, err
	}
	earlier, err := s.Remove(s.Users, s.Task...)
	if err != nil {
		return nil, err
	}
	work, err := s.Remove(s.Work, s.Task...)
	if err != nil {
		return nil, err
	}
	protected, err := s.Remove(s.Protected, s.Task...)
	if err != nil {
		return nil, err
	}
	older, recent := s.Split(work, strategy.Recent)
	input := s.InOrder(s.ActiveSummaries, earlier, task, older)
	task, err = s.InsertAfter(task, task[len(task)-1], gent.TextPart("Check the file count."))
	if err != nil {
		return nil, err
	}
	// Keep this attempt's message handles out of shared configuration.
	options := *strategy.Summary
	options.Retained = slices.Concat(task, protected, recent)
	summary, err := s.Summarize(ctx, input, &options)
	if err != nil {
		return nil, err
	}
	return s.Compose(task, summary, protected, recent)
}

// docs:end custom-summary

// docs:start review-exchange
func latestRead(s *gent.CompactionSession) (gent.Messages, gent.Messages, error) {
	reads := s.ToolCalls(s.Work).Named("get_policy")
	var remove, latest gent.Messages
	for _, call := range reads {
		exchange, err := s.Exchange(call)
		if err != nil {
			return nil, nil, err
		}
		remove = append(remove, exchange...)
		latest = exchange
	}
	remaining, err := s.Remove(s.Work, remove...)
	if err != nil {
		return nil, nil, err
	}
	return remaining, latest, nil
}

// docs:end review-exchange
