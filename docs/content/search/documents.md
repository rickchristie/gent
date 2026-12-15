SearchIndex supports Search, Add, Remove, and Swap. Adding an existing ID replaces that document.
Swap replaces the complete catalog atomically. Each adapter owns the document-to-index mapping.

## Search keywords

This example uses the existing policy document adapter:

{{example:search-keywords}}

## Search vectors

Use an existing embedder whose owner controls its lifetime:

{{example:search-vector}}

The chunk adapter splits documents within the embedder's token allowance. Search results retain
source snippets. Vectors are not a replacement for original readable document content.

## Adapt your document type

Implement ChunkAdapter for your own documents. This adapter uses the model's token counter when it
splits Markdown or plain text:

{{example:search-adapter}}

Give the adapter and an existing embedder to FlatIndex:

{{example:search-article}}

When `result.SnippetLocation` is present, use `location.Start` as a UTF-8 byte offset.
For a Bleve hit, it points to a matched term in the field and array element identified by
`location.Field` and `location.ArrayPositions`. For example, field `"tags"` and path
`[]int{1, 0}` select `tags[1][0]`. Bleve selects the display highlight separately.
For a vector match, the offset points to the chunk snippet in the adapter's canonical text.
Choose the context on each side of that offset. When the location is absent, show the snippet.
The application owns the shared embedder. Close it after all indexes and queries finish.

## Combine results

`first` and `second` are indexes of the same document type:

{{example:search-fused}}

Add documents to `index`, then call `index.Search(ctx, query, topK)` as in the earlier examples.
The fused index applies writes to its source indexes and combines their search results.

Set weights and normalization to match the score semantics of the sources. `WeightedLinearFuser`
sorts by decreasing score. Equal scores use ascending document IDs in Go string order before
the `topK` limit. If `policy-10` and `policy-2` tie for the last place, `policy-10` wins.
`FlatIndex` uses the same order when it selects candidates for fusion.

The search API also provides knee truncation and source-specific confidence settings.

## Supply another index

Implement `SearchIndex[Doc]` for another store. Implement ChunkAdapter for vector preparation or
BleveAdapter for keyword fields and queries. A custom Fuser combines named source results. Keep
concurrent updates and reads safe. Close owned resources after their users finish.

## Replace the catalog

Use the existing `ctx` and `index`:

{{example:search-update}}
