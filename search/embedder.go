package search

import (
	"context"
	"errors"
)

// ErrInputTooLong means the complete input does not fit the embedding model. Split a passage
// or revise the query before retrying. Batch errors include the zero-based input index.
var ErrInputTooLong = errors.New("search: embedding input exceeds model capacity")

// TokenCounter counts how many tokens a text produces when tokenized by a specific model's
// tokenizer. Token counts are model-specific — the same text produces different token counts
// with different tokenizers (SentencePiece BPE vs WordPiece, different vocabulary sizes).
//
// TokenCount is cheap (~12μs) compared to embedding (~15-200ms) because it only runs the
// tokenizer, not the neural network. ChunkAdapters use this to make token-aware chunking
// decisions without the cost of embedding.
type TokenCounter interface {
	// TokenCount counts the supplied text, including special tokens. The ONNX counter
	// excludes padding and model prefixes. It returns -1 for invalid input and 0 after Close.
	TokenCount(text string) int
}

// PassageCounter lets an embedder provide its preferred chunk size and count the exact input
// to EmbedText. The ONNX embedder implements this interface. Custom embedders that add a
// document prefix should implement it too. A prefix can change how the next word is tokenized.
type PassageCounter interface {
	TokenCounter
	MaxTokens() int
	OptimalChunkTokens() int
	PassageTokenCount(text string) (int, error)
}

// TokenCounterFunc is an adapter that lets an ordinary function satisfy the
// [TokenCounter] interface. Useful in tests to avoid constructing a full embedder.
type TokenCounterFunc func(text string) int

func (f TokenCounterFunc) TokenCount(text string) int { return f(text) }

// Embedder converts text into dense vector representations.
//
// Embedding is a lossy one-way compression: a 384-dimensional vector is 1,536 bytes
// representing potentially thousands of bytes of text. There is no inverse function — you
// cannot reconstruct text from a vector. This is why FlatIndex stores original chunk text
// alongside each vector (for Snippet in search results).
//
// The EmbedQuery and EmbedText distinction exists because some models (notably the e5 family)
// require different prefixes for queries vs documents. For e5-small, EmbedQuery prepends
// "query: " and EmbedText prepends "passage: ". Without these prefixes, retrieval quality
// degrades by 10-20% nDCG@10. Models that don't need prefixes (MiniLM, GTE) implement both
// identically.
//
// Embedder also implements [TokenCounter] so that ChunkAdapters can make token-aware chunking
// decisions using the same tokenizer that will process the text during embedding.
//
// Implementations must be safe for concurrent use.
type Embedder interface {
	TokenCounter

	// EmbedQuery produces a vector for a search query. For e5 models, prepends "query: ".
	// For nomic models, prepends "search_query: ". For BGE models, prepends
	// "Represent this sentence for searching relevant passages: ".
	EmbedQuery(ctx context.Context, text string) ([]float32, error)

	// EmbedText produces a vector for a text passage being indexed. For e5 models, prepends
	// "passage: ". For nomic models, prepends "search_document: ". For BGE models, no
	// prefix is added (query-only prefix model).
	EmbedText(ctx context.Context, text string) ([]float32, error)

	// EmbedTextBatch produces vectors for multiple text passages. More efficient than calling
	// EmbedText in a loop because it batches tokenization and inference.
	EmbedTextBatch(ctx context.Context, texts []string) ([][]float32, error)

	// MaxTokens returns the model's maximum sequence length, including prefixes and special
	// tokens. Return [ErrInputTooLong] for longer inputs. Never discard the end of an input.
	MaxTokens() int

	// Dimensions returns the output vector dimensionality. For multilingual-e5-small this
	// is 384.
	Dimensions() int

	// Close releases model resources (ONNX session, tokenizer). Must be called when the
	// Embedder is no longer needed.
	Close() error
}
