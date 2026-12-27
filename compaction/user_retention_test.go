package compaction

import (
	"context"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type keepWhole struct{ policy gent.RetentionPolicy }

func (k keepWhole) Compact(
	_ context.Context, s *gent.CompactionSession,
) (*gent.CompactionPlan, error) {
	users, err := s.Retain(s.Users, &k.policy)
	if err != nil {
		return nil, err
	}
	return s.Compose(users)
}

func TestRetentionMeasuresTheWholeAttachmentWithoutReading(t *testing.T) {
	type input struct{ limit int }
	type expected struct{ keep bool }
	type row struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []row{
		{"exact", input{9}, expected{true}},
		{"no caption fragment", input{8}, expected{false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := tt.Files()
			execCtx := tt.NewContext(t, &gent.Config{AttachmentStore: files})
			caption := gent.TextPart("Read.")
			setTestRecords(t, execCtx, []*gent.HistoryEntry{{Origin: gent.RecordUserInput,
				Messages: []*gent.MessageContent{{Role: gent.ChatMessageTypeHuman,
					Parts: []gent.ContentPart{caption, gent.PDFPart([]byte("data"))}}}}})
			stored := files.Writes()
			require.Len(t, stored, 1)
			want := []gent.ContentPart{gent.TextPart("!")}
			if tc.want.keep {
				want = []gent.ContentPart{caption, &stored[0]}
			}
			for range 2 {
				policy := keepWhole{gent.RetentionPolicy{MaxBytes: tc.in.limit, Marker: "!"}}
				require.NoError(t, applyTestCompaction(execCtx, policy))
				active := testScratchpad(t, execCtx)
				require.Len(t, active, 1)
				assert.Equal(t, want, active[0].Messages[0].Parts)
				assert.Empty(t, files.Reads())
			}
		})
	}
}

func TestUserRetentionBoundarySelection(t *testing.T) {
	type parts = []gent.ContentPart
	type input struct {
		messages []parts
		limit    int
		marker   string
	}
	type expected struct {
		messages []parts
		err      string
	}
	type row struct {
		name string
		in   input
		want expected
	}
	text := func(s string) parts { return parts{gent.TextPart(s)} }
	data, err := gent.DataPart(map[string]any{"a": 1})
	require.NoError(t, err)
	cached := gent.CachedContent{ContentPart: gent.TextPart("abcdef"),
		CacheControl: &gent.CacheControl{Type: "ephemeral"}}
	image := gent.ImageURLContent{URL: "image-url"}
	for _, test := range []row{
		{"full", input{[]parts{text("123"), text("456")}, 6, "!"},
			expected{[]parts{text("123"), text("456")}, ""}},
		{"boundary", input{[]parts{text("123"), text("456")}, 5, "!"},
			expected{[]parts{text("!"), text("456")}, ""}},
		{"booking", input{[]parts{text("Do not book this visit.")}, 21, "[cut]"},
			expected{[]parts{text("[cut]")}, ""}},
		{"booking exact", input{[]parts{text("Do not book this visit.")}, 23, "[cut]"},
			expected{[]parts{text("Do not book this visit.")}, ""}},
		{"booking short", input{[]parts{text("Do not book this visit.")}, 22, "[cut]"},
			expected{[]parts{text("[cut]")}, ""}},
		{"UTF-8", input{[]parts{text("é中")}, 4, "!"}, expected{[]parts{text("!")}, ""}},
		{"no skipping", input{[]parts{text("A"), text("123456")}, 5, "!"},
			expected{[]parts{text("!")}, ""}},
		{"multipart", input{[]parts{{image, gent.TextPart("new")}}, 6, "!"},
			expected{[]parts{text("!")}, ""}},
		{"notice only", input{[]parts{text("new")}, 1, "!"}, expected{[]parts{text("!")}, ""}},
		{"structured", input{[]parts{{data}}, 7, "!"}, expected{[]parts{{data}}, ""}},
		{"wrapped", input{[]parts{{cached}}, 4, "!"}, expected{[]parts{text("!")}, ""}},
		{"bad notice", input{[]parts{text("new")}, 3, "\xff"},
			expected{nil, "gent: retention allowance 3 must fit a valid 1-byte notice"}},
		{"invalid allowance", input{nil, 1, "!!"},
			expected{nil, "gent: retention allowance 1 must fit a valid 2-byte notice"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			execCtx := tt.NewContext(t, &gent.Config{})
			var original []*gent.HistoryEntry
			for _, p := range test.in.messages {
				original = append(original, &gent.HistoryEntry{Origin: gent.RecordUserInput,
					Messages: []*gent.MessageContent{{Role: gent.ChatMessageTypeHuman,
						Parts: p}}})
			}
			setTestRecords(t, execCtx, original)
			policy := keepWhole{gent.RetentionPolicy{MaxBytes: test.in.limit, Marker: test.in.marker}}
			for range 2 {
				err := applyTestCompaction(execCtx, policy)
				if test.want.err != "" {
					assert.EqualError(t, err, test.want.err)
					return
				}
				require.NoError(t, err)
				var actual []parts
				for _, entry := range testScratchpad(t, execCtx) {
					actual = append(actual, entry.Messages[0].Parts)
				}
				assert.Equal(t, test.want.messages, actual)
			}
		})
	}
}
