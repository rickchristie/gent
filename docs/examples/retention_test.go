package examples

import (
	"context"
	"testing"

	"github.com/rickchristie/gent"
	core "github.com/rickchristie/gent/internal/core"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type omitPrompts struct{}

func (omitPrompts) Compact(
	ctx context.Context, s *gent.CompactionSession,
) (*gent.CompactionPlan, error) {
	users, err := s.Retain(s.Users, &gent.RetentionPolicy{
		MaxBytes: 1, Marker: "!", Strategy: &NoUserRetention{},
	})
	if err != nil {
		return nil, err
	}
	return s.Compose(users)
}

func TestRetentionProposal(t *testing.T) {
	execCtx := tt.NewContext(t, &gent.Config{})
	entry := &gent.HistoryEntry{
		Origin: gent.RecordUserInput,
		Messages: []*gent.MessageContent{{
			Role: gent.ChatMessageTypeHuman, Parts: []gent.ContentPart{gent.TextPart("Prompt")},
		}},
	}
	require.NoError(t, execCtx.AppendRecord(entry, true))
	for range 2 {
		proposal, err := core.ProposeCompaction(execCtx, omitPrompts{})
		require.NoError(t, err)
		require.NoError(t, execCtx.UpdateHistory(*proposal))
		active, err := execCtx.Scratchpad()
		require.NoError(t, err)
		require.Len(t, active, 1)
		assert.Equal(t, []*gent.MessageContent{{
			Role: gent.ChatMessageTypeHuman, Parts: []gent.ContentPart{gent.TextPart("!")},
		}}, active[0].Messages)
	}
}
