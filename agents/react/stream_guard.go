package react

import (
	"context"

	"github.com/rickchristie/gent"
	agentutil "github.com/rickchristie/gent/agents"
)

// Assistant text can span many deltas. Each native call carries its own argument string.
// Only the byte budget is shared. Different tools can legitimately take identical input.
type responseGuard struct {
	config    agentutil.RepetitionConfig
	text      *agentutil.RepetitionDetector
	arguments []*agentutil.RepetitionDetector
	size      int
	limit     int
}

func (r *Agent[T]) newResponseGuard() *responseGuard {
	return &responseGuard{
		config: r.repetitionConfig,
		text:   agentutil.NewRepetitionDetector(r.repetitionConfig),
		limit:  r.maxResponseChars,
	}
}

func (g *responseGuard) check(parts []gent.ContentPart) *agentutil.RepetitionResult {
	for _, part := range parts {
		item, ok := part.(*gent.AssistantContent)
		if !ok || (item.Type != gent.AssistantContentIntermediary &&
			item.Type != gent.AssistantContentFinalAnswerCandidate) {
			continue
		}
		text := gent.ContentText(item.Content)
		g.size += len(text)
		if result := g.text.Feed(text); result != nil {
			return result
		}
	}
	choice := gent.ContentChoice{Parts: parts}
	for _, call := range choice.ToolCalls() {
		if call.FunctionCall == nil {
			continue
		}
		args := call.FunctionCall.Arguments
		g.size += len(args)
		if !g.config.Enabled || len(args) < g.config.BlockSize {
			continue
		}
		detector := agentutil.NewRepetitionDetector(g.config)
		if result := detector.Feed(args); result != nil {
			return result
		}
		if g.limit > 0 {
			g.arguments = append(g.arguments, detector)
		}
	}
	if g.limit <= 0 || g.size <= g.limit {
		return nil
	}
	// Apply the relaxed threshold only when the combined response is too large.
	if result := g.text.CheckAccumulated(); result != nil {
		return result
	}
	for _, detector := range g.arguments {
		if result := detector.CheckAccumulated(); result != nil {
			return result
		}
	}
	return &agentutil.RepetitionResult{Err: agentutil.ErrMaxResponseSize}
}

func finishGuardedStream(execCtx *gent.ExecutionContext, stream gent.Stream,
	acc *gent.StreamAccumulator, guard *agentutil.RepetitionResult,
) (*gent.ModelCallResponse, *agentutil.RepetitionResult, error) {
	stream.Close()
	response, err := stream.Response()
	// Closing a live stream can report cancellation. Only that expected error is recoverable;
	// a transport, recording, or cleanup failure still ends the run, including joined errors.
	if err != nil && !onlyStreamCancellation(err) {
		return nil, nil, err
	}
	if err := execCtx.Context().Err(); err != nil {
		return nil, nil, err
	}
	if response != nil && len(response.Choices) > 0 && response.Choices[0] != nil {
		choice := response.Choices[0]
		if err := choice.ValidateCompletion(); err != nil {
			return nil, nil, err
		}
		if choice.Completion.Status == gent.ModelStatusRefused ||
			choice.Completion.Status == gent.ModelStatusFailed {
			return response, nil, nil
		}
	}
	return acc.ResponseWithInfo(response), guard, nil
}

func onlyStreamCancellation(err error) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		causes := joined.Unwrap()
		for _, cause := range causes {
			if !onlyStreamCancellation(cause) {
				return false
			}
		}
		return len(causes) > 0
	}
	if wrapped, ok := err.(interface{ Unwrap() error }); ok {
		return onlyStreamCancellation(wrapped.Unwrap())
	}
	return err == context.Canceled
}
