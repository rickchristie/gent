package search

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// One token per rune plus two special tokens. The model prefix adds one rune. The pair
// "p:" is one token when combined, so measuring the two inputs separately gives a wrong fit.
type passageModel struct{ target, capacity int }

func (m passageModel) MaxTokens() int          { return m.capacity }
func (m passageModel) OptimalChunkTokens() int { return m.target }
func (m passageModel) TokenCount(text string) int {
	return utf8.RuneCountInString(strings.ReplaceAll(text, "p:", ":")) + 2
}

func (m passageModel) PassageTokenCount(text string) (int, error) {
	if !utf8.ValidString(text) {
		return 0, errors.New("invalid probe boundary")
	}
	return m.TokenCount("p" + text), nil
}

func TestChunkForEmbedding(t *testing.T) {
	type input struct {
		text, prefix string
		chunker      MarkdownChunker
	}
	type expected struct {
		chunks []Chunk
		err    string
	}
	type testCase struct {
		name string
		input
		expected
	}
	chunk := func(text, snippet string, offset int) Chunk {
		return Chunk{Text: text, Snippet: snippet, SnippetOffset: &offset}
	}
	model := passageModel{target: 7, capacity: 9}
	tests := []testCase{
		{"blank", input{text: "   "}, expected{}},
		{"below target", input{text: "  abc "}, expected{chunks: []Chunk{chunk("abc", "", 2)}}},
		{"whole above target", input{text: "abcde"}, expected{chunks: []Chunk{
			chunk("abcde", "", 0),
		}}},
		{"exact capacity with merged prefix", input{text: "abcdef", prefix: ":"},
			expected{chunks: []Chunk{chunk(":abcdef", "abcdef", 0)}}},
		{"force split", input{text: "租住🌳茶🍵界屋", prefix: "!"},
			expected{chunks: []Chunk{
				chunk("!租住🌳茶🍵", "租住🌳茶🍵", 0), chunk("!界屋", "界屋", 17),
			}}},
		{"model target", input{text: "ab cd"}, expected{chunks: []Chunk{
			chunk("ab", "", 0), chunk("cd", "", 3),
		}}},
		{"custom target", input{text: "ab cd", chunker: MarkdownChunker{ChunkSize: 8}},
			expected{chunks: []Chunk{chunk("ab cd", "", 0)}}},
		{"target cannot raise capacity", input{text: "abcdefg",
			chunker: MarkdownChunker{ChunkSize: 100, MaxTokens: 100}},
			expected{chunks: []Chunk{chunk("abcdef", "", 0), chunk("g", "", 6)}}},
		{"lower limit", input{text: "abcdef", chunker: MarkdownChunker{MaxTokens: 7}},
			expected{chunks: []Chunk{chunk("abcd", "", 0), chunk("ef", "", 4)}}},
		{"bounded overlap", input{text: "租住🌳茶🍵界 屋ab", prefix: ":",
			chunker: MarkdownChunker{ChunkOverlap: 10}},
			expected{chunks: []Chunk{
				chunk(":租住🌳茶🍵界", "租住🌳茶🍵界", 0), chunk(":🍵界 屋ab", "屋ab", 21),
			}}},
		{"no room for overlap", input{text: "abcdef 輸出甲乙丙丁",
			chunker: MarkdownChunker{ChunkOverlap: 48}},
			expected{chunks: []Chunk{chunk("abcdef", "", 0), chunk("輸出甲乙丙丁", "", 7)}}},
		{"prefix fills input", input{text: "a", prefix: "123456"}, expected{
			err: "search: embedding input exceeds model capacity: cannot fit source " +
				"at byte 0 with required context in 9 tokens",
		}},
		{"no partial sections", input{text: `# Title
## Body`}, expected{
			err: "search: embedding input exceeds model capacity: cannot fit source " +
				"at byte 8 with required context in 9 tokens",
		}},
		{"nul", input{text: "yes\x00no"}, expected{err: "search: embedding input contains NUL"}},
		{"invalid prefix", input{text: "abc", prefix: "\xff"},
			expected{err: "search: embedding input must be valid UTF-8"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			chunks, err := tc.chunker.ChunkForEmbedding(tc.text, tc.prefix, model)
			got := expected{chunks: chunks}
			if err != nil {
				got.err = err.Error()
			}
			assert.Equal(t, tc.expected, got)
			for _, ch := range chunks {
				n, err := model.PassageTokenCount(ch.Text)
				require.NoError(t, err)
				assert.LessOrEqual(t, n, model.capacity)
			}
		})
	}
}

func TestEmbeddingHeadingContext(t *testing.T) {
	const lead = `# A
## B
### C
#### D
##### E
`
	const last = `###### F
`
	const prefix = "metadata. "
	const deep = `metadata. h1: A | h2: B | h3: C | h4: D | h5: E
`
	model := passageModel{target: 30, capacity: len(deep) + 3 + 8}
	chunker := MarkdownChunker{}
	text := lead + last + strings.Repeat("租", 18)
	chunks, err := chunker.ChunkForEmbedding(text, prefix, model)
	require.NoError(t, err)
	require.Len(t, chunks, 9)
	at := func(body string, offset int) Chunk {
		return Chunk{
			Text: deep + body, Snippet: body, SnippetOffset: &offset,
			Metadata: map[string]string{"h1": "A", "h2": "B", "h3": "C", "h4": "D", "h5": "E"},
		}
	}
	start := len(lead) + len(last)
	assert.Equal(t, []Chunk{
		at("###### F", len(lead)),
		at("租租租租租租租租", start),
		at("租租租租租租租租", start+24),
		at("租租", start+48),
	}, chunks[5:])
}

func TestEmbeddingNaturalBreaks(t *testing.T) {
	const text = `Ab. Cd. Ef.

Go home now.`
	chunker := MarkdownChunker{MaxTokens: 7}
	chunks, err := chunker.ChunkForEmbedding(text, "", TokenCounterFunc(utf8.RuneCountInString))
	require.NoError(t, err)
	at := func(body string, start int) Chunk {
		return Chunk{Text: body, SnippetOffset: &start}
	}
	assert.Equal(t, []Chunk{
		at("Ab. Cd.", 0), at("Ef.", 8), at("Go home", 13), at("now.", 21),
	}, chunks)
}

func TestEmbeddingInsufficientCapacity(t *testing.T) {
	chunker := MarkdownChunker{}
	chunks, err := chunker.ChunkForEmbedding("a", "", passageModel{target: 2, capacity: 3})
	assert.Nil(t, chunks)
	assert.ErrorIs(t, err, ErrInputTooLong)
}

// Exact offsets let an application fetch a fresh excerpt without keeping the original
// snippet in its index. Every gap must be whitespace between source passages.
func FuzzEmbeddingCoverage(f *testing.F) {
	f.Add("租住🌳茶🍵界屋", 2, 3)
	f.Add(`# Terms
## Coverage
One. Two. Three.

One. Two. Three.`, 28, 16)
	f.Add("one  two   three\tend", 11, 1)
	f.Add("租住\t🌍 🏡", 5, 48)
	f.Fuzz(func(t *testing.T, text string, size, overlap int) {
		if !utf8.ValidString(text) || strings.IndexByte(text, 0) >= 0 {
			return
		}
		capacity := 5 + (size & 511)
		model := passageModel{target: max(1, capacity/2), capacity: capacity}
		c := MarkdownChunker{ChunkOverlap: overlap & 127}
		chunks, err := c.ChunkForEmbedding(text, "!", model)
		if errors.Is(err, ErrInputTooLong) {
			assert.Nil(t, chunks)
			// A single rune always fits without heading ancestors.
			hasAncestors := false
			for _, sec := range c.parseSections(text) {
				if len(sec.ancestors) > 0 {
					hasAncestors = true
				}
			}
			assert.True(t, hasAncestors)
			return
		}
		require.NoError(t, err)
		end := 0
		for _, ch := range chunks {
			n, err := model.PassageTokenCount(ch.Text)
			require.NoError(t, err)
			require.LessOrEqual(t, n, capacity)
			require.NotNil(t, ch.SnippetOffset)
			require.NotEmpty(t, ch.Snippet)
			start := *ch.SnippetOffset
			require.GreaterOrEqual(t, start, end)
			require.LessOrEqual(t, start+len(ch.Snippet), len(text))
			assert.Equal(t, "", strings.TrimSpace(text[end:start]))
			end = start + len(ch.Snippet)
			assert.Equal(t, text[start:end], ch.Snippet)
			assert.Equal(t, ch.Snippet, ch.Text[len(ch.Text)-len(ch.Snippet):])
		}
		assert.Equal(t, "", strings.TrimSpace(text[end:]))
	})
}
