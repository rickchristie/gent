SearchIndex supports Search, Add, Remove, and Swap. Adding an existing ID replaces that document.
Swap replaces the complete catalog. Each adapter owns the document-to-index mapping.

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

## Limit chunks before embedding

Use `search.WithMaxChunks` to cap the total number of chunks in a vector index. For example,
two short policies can produce three chunks if one policy includes synthetic queries. A limit
of two rejects that catalog before the first embedding request. A limit of three accepts it,
and `ChunkCount()` returns 3.

Here `policies` is a map from ID to `*policy.Policy`. The `fusedSearch` helper combines a new
keyword index and the vector index as shown above. The application defines `errInvalidCatalog`.

{{example:search-chunk-limit}}

With a limit, `Swap` calls the adapter once per document and keeps the embedding inputs until
the catalog passes the check. It stops as soon as the count exceeds the limit. Documents need
no chunk cache. Omit the option to embed one document at a time without a limit. An explicit
zero allows only an empty index. Use a nonnegative limit.

`ChunkCount()` reads the published index. A rejected replacement leaves its count and results
unchanged. `Add` excludes chunks for the ID it replaces. `Remove` frees that space.

`FusedIndex.Swap` checks all directly registered, capped vector indexes before it updates any
source. Each limit applies to one index. Other failures, such as an embedding error, can still
leave sources at different versions. Build a new pair and publish it only after `Swap` succeeds.
