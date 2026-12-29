package agents

import (
	"hash/fnv"

	"github.com/rickchristie/gent"
)

// ErrRepetitionDetected is returned when the repetition detector
// identifies a degenerate loop in the model's streaming output.
var ErrRepetitionDetected = gent.ErrRepetitionDetected

// ErrMaxResponseSize is returned when the accumulated response
// exceeds the configured byte limit.
var ErrMaxResponseSize = gent.ErrMaxResponseSize

// RepetitionAction controls what happens when repetition is detected.
type RepetitionAction string

const (
	// RepetitionRecover discards the affected response and asks for a different approach.
	// This is the default. Configure execution limits to bound the number of attempts.
	RepetitionRecover RepetitionAction = ""
	// RepetitionTerminate ends the attempt with ErrRepetitionDetected.
	RepetitionTerminate RepetitionAction = "terminate"
)

// RepetitionConfig configures the streaming repetition detector.
type RepetitionConfig struct {
	// Enabled controls whether repetition detection runs. Default: true.
	Enabled bool

	// Action controls recovery behavior. Default: RepetitionRecover.
	Action RepetitionAction

	// BlockSize is the number of bytes per detection block. Smaller blocks detect
	// shorter loops faster but increase false positive risk. Default: 400 (~100 tokens).
	BlockSize int

	// ExactThreshold is the number of times an exact block must repeat before
	// triggering. Default: 3 (original + 2 repeats).
	ExactThreshold int

	// SimilarThreshold is the number of near-duplicate blocks (SimHash Hamming
	// distance <= MaxHammingDist) before triggering. Default: 3.
	SimilarThreshold int

	// MaxHammingDist is the maximum Hamming distance between two SimHash fingerprints
	// to consider them near-duplicates. Default: 5 (out of 64 bits, ~92% similarity).
	// Start loose and tighten if you get false positives.
	MaxHammingDist int

	// RecoverMessage is the complete reminder before the loop applies its wrapper.
	// An empty value selects DefaultRecoverMessage.
	RecoverMessage string
}

// DefaultRecoverMessage avoids quoting an incomplete response or claiming a tool ran.
const DefaultRecoverMessage = "Your response repeated itself. Try a different approach. " +
	"Check confirmed tool results before repeating an action."

// DefaultMaxResponseChars is the combined byte limit for assistant text and tool arguments.
const DefaultMaxResponseChars = 16000

// DefaultResponseTooLongMessage is injected when a response exceeds MaxResponseChars
// but does NOT contain repetition — it's genuinely too long, not looping.
const DefaultResponseTooLongMessage = `Your response was too long and was truncated. ` +
	`Please be more concise. Break your reasoning into smaller steps — output one action ` +
	`at a time rather than planning everything in a single response.`

// DefaultRepetitionConfig returns sensible defaults for repetition detection.
func DefaultRepetitionConfig() RepetitionConfig {
	return RepetitionConfig{
		Enabled:          true,
		Action:           RepetitionRecover,
		BlockSize:        400,
		ExactThreshold:   3,
		SimilarThreshold: 3,
		MaxHammingDist:   5,
		RecoverMessage:   DefaultRecoverMessage,
	}
}

// RepetitionResult is returned by the detector when repetition is found.
type RepetitionResult struct {
	// Err is ErrRepetitionDetected or ErrMaxResponseSize.
	Err error
	// RepeatedBlock is the raw text block that was detected as repeating.
	// Empty for max response size errors.
	RepeatedBlock string
}

// RepetitionDetector monitors streaming text for degenerate loops.
// It uses two complementary strategies:
//
//  1. Exact block matching via FNV-1a hash: detects verbatim repetition of paragraph-sized blocks.
//  2. Near-duplicate detection via SimHash: detects blocks with minor word-level variations.
//
// Blocks are extracted with 50% overlap (stride = BlockSize/2) to catch repeating units that
// do not align with fixed block boundaries. Use a separate detector per independent input.
// The ReAct loop enforces the combined size limit.
type RepetitionDetector struct {
	cfg RepetitionConfig

	// Accumulated text buffer.
	buf []byte

	// Offset of the next full or half-block boundary.
	nextBlockStart int

	// Exact match: FNV hash -> repetition count.
	exactHashes map[uint64]int

	// SimHash: list of fingerprints for near-duplicate comparison.
	simHashes       []uint64
	similarRunCount int
}

// NewRepetitionDetector creates a new RepetitionDetector with the given config.
func NewRepetitionDetector(cfg RepetitionConfig) *RepetitionDetector {
	return &RepetitionDetector{
		cfg:         cfg,
		exactHashes: make(map[uint64]int),
	}
}

// nextStart visits each block boundary and its midpoint. For odd sizes the two steps
// differ by one byte. Rounding both down would skip the start of the next exact repeat.
func (d *RepetitionDetector) nextStart(start int) int {
	size := d.cfg.BlockSize
	if size < 2 {
		return start + 1
	}
	if start%size == 0 {
		return start + size/2
	}
	return start + (size - size/2)
}

// Feed adds new text to the detector and checks for repetition.
// Returns a non-nil RepetitionResult if a kill condition is met, nil otherwise.
func (d *RepetitionDetector) Feed(text string) *RepetitionResult {
	if !d.cfg.Enabled {
		return nil
	}

	d.buf = append(d.buf, text...)

	// Overlapping windows also catch repetitions between whole block boundaries.
	for d.nextBlockStart <= len(d.buf)-d.cfg.BlockSize {
		block := d.buf[d.nextBlockStart : d.nextBlockStart+d.cfg.BlockSize]
		d.nextBlockStart = d.nextStart(d.nextBlockStart)

		// Exact match detection.
		h := fnvHash(block)
		d.exactHashes[h]++
		if d.exactHashes[h] >= d.cfg.ExactThreshold {
			return &RepetitionResult{Err: ErrRepetitionDetected, RepeatedBlock: string(block)}
		}

		// Near-duplicate detection via SimHash.
		sh := simHash(block)
		if d.isNearDuplicate(sh) {
			d.similarRunCount++
			if d.similarRunCount >= d.cfg.SimilarThreshold {
				return &RepetitionResult{
					Err: ErrRepetitionDetected, RepeatedBlock: string(block),
				}
			}
		} else {
			d.similarRunCount = 0
		}
		d.simHashes = append(d.simHashes, sh)
	}

	return nil
}

// CheckAccumulated runs repetition detection on whatever content has been accumulated
// so far, with a relaxed threshold (ExactThreshold - 1, SimilarThreshold - 1). This is
// used when MaxResponseChars truncates a response — we check if the truncated content
// shows signs of looping even if the normal streaming detection hasn't triggered yet.
// Returns non-nil RepetitionResult if repetition is found, nil if the content looks clean.
func (d *RepetitionDetector) CheckAccumulated() *RepetitionResult {
	if !d.cfg.Enabled {
		return nil
	}
	// Check if any exact hash appeared at least twice (relaxed from threshold).
	for h, count := range d.exactHashes {
		if count >= max(d.cfg.ExactThreshold-1, 2) {
			// Find the block text for the repeated hash.
			block := d.findBlockByHash(h)
			return &RepetitionResult{Err: ErrRepetitionDetected, RepeatedBlock: block}
		}
	}
	// Check if any SimHash pair is within distance (relaxed consecutive requirement).
	if d.similarRunCount >= max(d.cfg.SimilarThreshold-1, 2) {
		return &RepetitionResult{Err: ErrRepetitionDetected}
	}
	return nil
}

// findBlockByHash scans the buffer for a block whose FNV hash matches. Returns empty
// string if not found (should not happen since the hash came from our own blocks).
func (d *RepetitionDetector) findBlockByHash(target uint64) string {
	for start := 0; start <= len(d.buf)-d.cfg.BlockSize; start = d.nextStart(start) {
		block := d.buf[start : start+d.cfg.BlockSize]
		if fnvHash(block) == target {
			return string(block)
		}
	}
	return ""
}

// isNearDuplicate checks if the given SimHash is within
// MaxHammingDist of any previously seen fingerprint.
func (d *RepetitionDetector) isNearDuplicate(sh uint64) bool {
	for _, prev := range d.simHashes {
		if hammingDistance(sh, prev) <= d.cfg.MaxHammingDist {
			return true
		}
	}
	return false
}

// --- Hash functions ---

// fnvHash computes a 64-bit FNV-1a hash of the block.
func fnvHash(data []byte) uint64 {
	h := fnv.New64a()
	h.Write(data)
	return h.Sum64()
}

// simHash computes a 64-bit SimHash fingerprint from word-level 5-grams.
// Each 5-gram is hashed and votes on each bit position:
// if the hash bit is 1, the counter increments; if 0, it decrements.
// The final fingerprint has bit i = 1 if counter[i] > 0.
func simHash(data []byte) uint64 {
	var counters [64]int

	// Extract words (split on whitespace).
	words := splitWords(data)
	if len(words) < 5 {
		// Too few words for 5-grams — hash the whole block.
		h := fnvHash(data)
		return h
	}

	// Generate 5-grams and vote.
	for i := 0; i <= len(words)-5; i++ {
		gram := joinWords(words[i : i+5])
		h := fnvHash(gram)
		for bit := range 64 {
			if h&(1<<bit) != 0 {
				counters[bit]++
			} else {
				counters[bit]--
			}
		}
	}

	// Build fingerprint.
	var fingerprint uint64
	for bit := range 64 {
		if counters[bit] > 0 {
			fingerprint |= 1 << bit
		}
	}
	return fingerprint
}

// hammingDistance returns the number of differing bits between two 64-bit values.
func hammingDistance(a, b uint64) int {
	x := a ^ b
	count := 0
	for x != 0 {
		count++
		x &= x - 1 // Clear lowest set bit.
	}
	return count
}

// splitWords splits data on ASCII whitespace, returning byte
// slices pointing into the original data.
func splitWords(data []byte) [][]byte {
	var words [][]byte
	start := -1
	for i, b := range data {
		if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
			if start >= 0 {
				words = append(words, data[start:i])
				start = -1
			}
		} else if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		words = append(words, data[start:])
	}
	return words
}

// joinWords concatenates word slices with a space separator.
func joinWords(words [][]byte) []byte {
	size := 0
	for _, w := range words {
		size += len(w) + 1
	}
	buf := make([]byte, 0, size)
	for i, w := range words {
		if i > 0 {
			buf = append(buf, ' ')
		}
		buf = append(buf, w...)
	}
	return buf
}
