package search

// Chunk is a piece of text produced by a ChunkAdapter, ready for embedding. It carries the
// text content and optional metadata extracted during chunking (e.g., the Markdown heading
// hierarchy).
//
// The Text field contains the full content to be embedded, including any heading ancestors
// prepended by the chunker for context. The Metadata field stores structured information
// about where this chunk sits in the source document.
type Chunk struct {
	// Text is the chunk content to be embedded. For Markdown documents, this includes
	// heading ancestors prepended for context. For example, a paragraph under
	// "# Terms of Service > ## Refund Policy" gets those headings prepended:
	//
	//   # Terms of Service
	//   ## Refund Policy
	//   Full refunds are processed within 5-7 days...
	Text string

	// Snippet is the raw source text returned when this chunk matches. By default, an empty
	// Snippet falls back to Text. With [WithFlatSnippetText] set to false, adapters can
	// omit Snippet even if Text contains generated prefixes or synthetic queries.
	Snippet string

	// Metadata contains structured information about the chunk's position in the document.
	// For Markdown documents, the MarkdownChunker populates heading hierarchy:
	//   {"h1": "Terms of Service", "h2": "Refund Policy"}
	//
	// Currently used for future features (e.g. filtering). The primary
	// context mechanism is prepending heading ancestors to Text.
	Metadata map[string]string

	// SnippetOffset is the optional UTF-8 byte start of the match in the adapter's canonical
	// source. With snippet text enabled, Snippet (or its Text fallback) must match the
	// source at this position. With text disabled, point to the original passage even if
	// Text has a generated prefix. Use nil when there is no source position.
	// FlatIndex rejects negative offsets but cannot check the source length.
	SnippetOffset *int
}
