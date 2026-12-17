package search

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// ChunkForEmbedding splits a document with the counter supplied to [ChunkAdapter.Chunks].
// Pass prefix verbatim, including any separator it needs. Each Text includes the prefix and
// heading context. Snippet (or its Text fallback) and SnippetOffset refer to the input only.
//
// The embedder supplies the target and capacity. ChunkSize overrides the target. An unbroken
// passage can exceed the target, but must fit the model. MaxTokens can lower the ceiling and
// is required for a counter without MaxTokens(). A plain counter must count all input tokens.
// Pass the embedder itself to preserve its [PassageCounter] behavior.
//
// Overlap adds context only where it fits. If a required prefix leaves no room for source
// text, the method returns [ErrInputTooLong] and no partial result.
func (c *MarkdownChunker) ChunkForEmbedding(
	text, prefix string, tc TokenCounter,
) ([]Chunk, error) {
	if err := validateEmbeddingText(text); err != nil {
		return nil, err
	}
	if err := validateEmbeddingText(prefix); err != nil {
		return nil, err
	}
	if strings.TrimSpace(text) == "" {
		return nil, nil
	}
	s, err := c.splitter(tc)
	if err != nil {
		return nil, err
	}
	for _, sec := range c.parseSections(text) {
		s.section = sec
		s.prefix = prefix + sec.ancestorPrefix()
		if err := s.split(sec.content, sec.startByte, contentSeparators); err != nil {
			return nil, err
		}
	}
	return s.chunks, nil
}

// The native tokenizer reads a NUL-terminated UTF-8 string. Reject input that it would
// shorten or replace before counting or embedding it.
func validateEmbeddingText(text string) error {
	if !utf8.ValidString(text) {
		return errors.New("search: embedding input must be valid UTF-8")
	}
	if strings.IndexByte(text, 0) >= 0 {
		return errors.New("search: embedding input contains NUL")
	}
	return nil
}

type passageSplitter struct {
	count    func(string) (int, error)
	target   int
	limit    int
	overlap  int
	section  section
	prefix   string
	previous string
	chunks   []Chunk
}

func (c *MarkdownChunker) splitter(tc TokenCounter) (*passageSplitter, error) {
	if c.ChunkSize < 0 || c.MaxTokens < 0 || c.ChunkOverlap < 0 {
		return nil, errors.New("search: chunk sizes and overlap must be nonnegative")
	}
	s := &passageSplitter{target: c.ChunkSize, limit: c.MaxTokens, overlap: c.ChunkOverlap}
	if model, ok := tc.(interface{ MaxTokens() int }); ok {
		if s.limit == 0 || model.MaxTokens() < s.limit {
			s.limit = model.MaxTokens()
		}
	}
	if s.limit <= 0 {
		return nil, errors.New("search: embedding requires a positive MaxTokens")
	}
	if model, ok := tc.(PassageCounter); ok {
		s.count = model.PassageTokenCount
		if s.target == 0 {
			s.target = model.OptimalChunkTokens()
		}
	} else {
		s.count = func(text string) (int, error) { return tc.TokenCount(text), nil }
	}
	if s.target <= 0 || s.target > s.limit {
		s.target = s.limit
	}
	return s, nil
}

// Count the assembled input every time. Separate counts can charge special tokens twice
// or miss tokens formed at a join.
func (s *passageSplitter) tokens(body string) (int, error) {
	n, err := s.count(s.prefix + body)
	if err != nil {
		return 0, err
	}
	if n < 0 {
		return 0, errors.New("search: invalid embedding token count")
	}
	return n, nil
}

func (s *passageSplitter) split(text string, offset int, separators []string) error {
	start, end := trimSpaceSpan(text, 0, len(text))
	if start == end {
		return nil
	}
	text, offset = text[start:end], offset+start
	n, err := s.tokens(text)
	if err != nil {
		return err
	}
	if n <= s.target {
		return s.emit(text, offset, n)
	}
	// A heading line belongs with its title. In a deep section, the ancestors alone
	// can use most of the target and otherwise separate the '#' marks from the title.
	if n <= s.limit && headingLevel(text) > 0 && !strings.Contains(text, "\n") {
		return s.emit(text, offset, n)
	}
	for i, sep := range separators {
		if strings.Contains(text, sep) {
			return s.group(text, offset, sep, separators[i+1:])
		}
	}
	if n <= s.limit {
		return s.emit(text, offset, n)
	}
	return s.forceSplit(text, offset)
}

// Pack adjacent paragraphs, lines, sentences or words. Only descend to a finer separator
// when one unit exceeds the target. Keep byte positions instead of rebuilding the source.
func (s *passageSplitter) group(text string, offset int, sep string, finer []string) error {
	var ends []int
	for pos := 0; ; {
		i := strings.Index(text[pos:], sep)
		if i < 0 {
			break
		}
		pos += i + len(sep)
		ends = append(ends, pos)
	}
	ends = append(ends, len(text))
	start := 0
	for len(ends) > 0 {
		units, err := fittingLength(len(ends), func(k int) (bool, error) {
			n, err := s.tokens(strings.TrimSpace(text[start:ends[k-1]]))
			return n <= s.target, err
		})
		if err != nil {
			return err
		}
		units = max(1, units)
		end := ends[units-1]
		if err := s.split(text[start:end], offset+start, finer); err != nil {
			return err
		}
		start, ends = end, ends[units:]
	}
	return nil
}

func (s *passageSplitter) forceSplit(text string, offset int) error {
	for len(text) > 0 {
		length, err := fittingLength(len(text), func(k int) (bool, error) {
			end := runeBoundary(text, k)
			if end == 0 {
				return true, nil
			}
			n, err := s.tokens(text[:end])
			return n <= s.limit, err
		})
		if err != nil {
			return err
		}
		end := runeBoundary(text, length)
		if end == 0 {
			return fmt.Errorf("%w: cannot fit source at byte %d with required context "+
				"in %d tokens", ErrInputTooLong, offset, s.limit)
		}
		n, err := s.tokens(text[:end])
		if err != nil {
			return err
		}
		if err := s.emit(text[:end], offset, n); err != nil {
			return err
		}
		text, offset = text[end:], offset+end
	}
	return nil
}

func (s *passageSplitter) emit(body string, offset, tokens int) error {
	if tokens > s.limit {
		return fmt.Errorf("%w: received %d tokens, maximum %d", ErrInputTooLong, tokens, s.limit)
	}
	text := s.prefix + body
	if s.overlap > 0 && s.previous != "" && tokens < s.limit {
		// A suffix contains only literal source. Never copy generated context or earlier
		// overlap into the next passage. Limit the extra cost on the complete input.
		budget := tokens + min(s.overlap, s.limit-tokens)
		length, err := fittingLength(len(s.previous), func(k int) (bool, error) {
			start := runeBoundary(s.previous, len(s.previous)-k)
			n, err := s.tokens(s.previous[start:] + " " + body)
			return n <= budget, err
		})
		if err != nil {
			return err
		}
		if length > 0 {
			start := runeBoundary(s.previous, len(s.previous)-length)
			text = s.prefix + s.previous[start:] + " " + body
		}
	}
	chunk := Chunk{Text: text, SnippetOffset: &offset, Metadata: s.section.headingMap()}
	if text != body {
		chunk.Snippet = body
	}
	s.chunks = append(s.chunks, chunk)
	s.previous = body
	return nil
}

func runeBoundary(text string, pos int) int {
	for pos > 0 && pos < len(text) && !utf8.RuneStart(text[pos]) {
		pos--
	}
	return pos
}

// Grow the probe before bisecting so a long document does not require tokenizing the
// entire remaining suffix for each chunk. Token counts can decrease when pieces merge.
// A conservative split is safe because every positive result passed the exact check.
func fittingLength(length int, fits func(int) (bool, error)) (int, error) {
	lo, hi := 0, 1
	for {
		ok, err := fits(hi)
		if err != nil {
			return 0, err
		}
		if !ok {
			break
		}
		if hi == length {
			return hi, nil
		}
		lo, hi = hi, hi+min(hi, length-hi)
	}
	for lo+1 < hi {
		mid := lo + (hi-lo)/2
		ok, err := fits(mid)
		if err != nil {
			return 0, err
		}
		if ok {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo, nil
}
