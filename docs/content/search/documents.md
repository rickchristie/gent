Use `Add` and `Remove` for changed IDs. Give `Sync` the complete catalog to repair missed
updates. Use `Load` to start from disk without reading source documents. All three built-in
indexes support these operations. In-memory indexing remains the default.

## Search keywords

This example uses the existing policy document adapter:

{{example:search-keywords}}

Gent uses Bleve's Scorch engine in memory and on disk. It sorts matches by descending score,
then by ascending document ID before applying the result limit. This keeps the same documents
in a tie when Scorch merges segments. Close the index to stop its workers, even in memory.

## Search vectors

Use an existing embedder whose owner controls its lifetime:

{{example:search-vector}}

The chunk adapter splits documents within the embedder's token allowance. By default, results
include snippet text. Keep the original documents if you need to read the full content.

## Adapt your document type

Implement ChunkAdapter for your own documents. This adapter uses the model's token counter when it
splits Markdown or plain text:

{{example:search-adapter}}

Pass the counter itself so Gent can count the model prefix and special tokens. To add
metadata, use `chunker.ChunkForEmbedding(article.Body, "Topic: returns\n", counter)`.
Gent includes that exact prefix in each embedding. Byte offsets and snippets refer to the
article body. If the topic varies by document, include it in your fingerprint.

Gent splits at headings, paragraphs, lines, sentences and words. The preferred size comes
from the model. Set `ChunkSize` to change it. For example, multilingual E5 small targets
384 tokens. A single 420-token passage with no breaks fits its 512-token capacity.
A longer passage that exceeds capacity splits at UTF-8 boundaries. Gent only adds overlap
where it fits. If the required prefix and headings leave no room for a source character,
Gent returns `search.ErrInputTooLong` with the source byte position.

Use `Chunk` for general text splitting. It has no model capacity check.

Give the adapter and an existing embedder to FlatIndex:

{{example:search-article}}

When `result.SnippetLocation` is present, use `location.Start` as a UTF-8 byte offset.
For a Bleve hit, it points to a matched term in the field and array element identified by
`location.Field` and `location.ArrayPositions`. For example, field `"tags"` and path
`[]int{1, 0}` select `tags[1][0]`. Bleve selects the display highlight separately.
For a vector match, the offset points to the passage in the adapter's canonical text.
Choose the context on each side of that offset. When the location is absent, you can show
the snippet if the index supplies one.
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

## Build snippets from current content

If your service reads the latest Markdown after a search, turn off snippet text on both
indexes. This example uses the same `fusedSearch` helper and the caller's embedder.

{{example:search-locations}}

Each hit has an empty `Snippet`. Scores, order and `SnippetLocation` stay the same. If you
disable text on only one index, the winning source still supplies both fields. A match from
that index has no text even if the other index has a snippet.

- Bleve skips highlighting and the document ID fallback. Keep term vectors for locations.
  Your adapter's mapping still controls which fields Bleve stores.
- FlatIndex embeds `Chunk.Text` as usual. It keeps neither `Chunk.Snippet` nor the fallback
  text with the vector. Your adapter can omit `Snippet` and set `SnippetOffset` to the byte
  position in the original body. For a synthetic query with no source position, use `nil`.

Check the source before slicing. For example, `PolicyChunkAdapter` adds an ID heading to
the indexed Markdown, so its offsets include that heading. A keyword match can also point to
a title or tag. If the source changed or the position is missing, use a safe excerpt from the
current body. Check byte bounds and UTF-8 boundaries.

## Supply another index

Implement `SearchIndex[Doc]` for another store. Implement ChunkAdapter for vector preparation or
BleveAdapter for keyword fields and queries. A custom Fuser combines named source results. Keep
concurrent updates and reads safe. Close owned resources after their users finish.

Implement `Add(ctx context.Context, docs map[string]Doc) error` and `Remove(ids ...string) error`
alongside `Search` and `Swap`. Each method receives the whole update. Keep the input read-only.
Implement `SyncIndex[Doc]` for incremental reconciliation. Otherwise `FusedIndex.Sync` calls
your `Swap`. Implement `LoadableIndex` to check and restore your own saved catalog. Without it,
a fused load returns false. A custom index must verify its own consistency. Gent can compare
publication IDs only for its built-in sources.

## Replace the catalog

Use `Swap` to replace all documents. When you know that most documents are unchanged, prefer
`Sync`. An empty map clears the catalog. `Sync` rejects a nil map to prevent accidental deletion.
A page of documents is not a complete catalog. Passing one page to either operation removes
all IDs that are absent from the page.

{{example:search-update}}

## Limit chunks before embedding

Use `search.WithMaxChunks` to cap the total number of chunks in a vector index. For example,
two short policies can produce three chunks if one policy includes synthetic queries. A limit
of two rejects that catalog before the first embedding request. A limit of three accepts it,
and `ChunkCount()` returns 3.

Here `policies` is a map from ID to `*policy.Policy`. The `fusedSearch` helper combines a new
keyword index and the vector index as shown above. The application defines `errInvalidCatalog`.

{{example:search-chunk-limit}}

With a limit, Gent counts cached and new chunks. It keeps pending inputs until the catalog
passes the check and stops as soon as the count exceeds the limit. Documents need no temporary
chunk field. An explicit zero allows only an empty index. Use a nonnegative limit. Without
a limit or a cache, `Swap` embeds one document at a time.

`ChunkCount()` reads the published index. A rejected replacement leaves its count and results
unchanged. `Add` excludes all chunks it replaces before checking the new count. One document
can grow if another shrinks in the same update. `Remove` frees space for future updates.

`FusedIndex` checks each directly registered vector index with a limit before the first
embedding or publication. Each limit applies to its own source.

## Reuse embeddings across restarts

Use one private local directory per index and one writer process per directory. The files can
contain sensitive source text even when snippets are disabled. Open one vector cache handle
at service startup. Give it to each vector index that uses the same catalog.

{{example:search-cache-open}}

For a Gent ONNX model without `PostProcess`, pass an empty `embeddingVersion`. Gent checks the
model and tokenizer bytes, processing settings, token limit and dimensions. For a custom model,
supply a stable version for all those inputs. Include any `PostProcess` function and settings.
Without a required version, `Load` and `Sync` return an error. `Swap` can still build in memory.

### Keep the keyword index on disk

Open a native Bleve index for the same documents. The constructor reserves the directory.
A second writer gets an error. Gent checks the mapping, including analyzers and indexed fields.
Change `IndexVersion` when conversion or fingerprint rules change. Query boosts, fusion weights
and highlighting do not invalidate the stored index.

{{example:search-cache-words}}

Combine `keyword` and `vector` with the earlier `fusedSearch` helper. Use the same fused index
for every update. When the service stops, finish all reads and updates. Check errors from
`keyword.Close()` and `cache.Close()`. The embedder has its own lifetime.

### Start without a source query

On startup, the example calls `readAll` only on a cache miss. If loading fails, it returns the
error to the service. Log the cause. A complete `Sync` can rebuild damaged files. Correct a
storage or capacity problem first.

{{example:search-cache-load}}

A true result means the saved sources agree. Even an empty catalog can load successfully.
No document conversion, tokenization or embedding runs on this path. Model construction and
each search query can still cost time. A true result says nothing about later database edits.
Apply pending changes before serving if your application requires current results. Always
check access to the current document before disclosing it.

A missing index, incompatible settings or different publication IDs give `false, nil`.
An index built with a different keyword engine also gives `false, nil`. Call `Sync` with the
complete source catalog before serving queries. Gent builds a new Scorch index and can reuse
compatible vectors. No change to `IndexVersion` is necessary for the engine switch.

A damaged file or exceeded limit gives `false` and an error. Gent only reads a complete journal.
For a vector file written before Gent v0.22.0, use `Sync` with the full catalog. This recomputes
every vector before publishing the new index. A partial update cannot repair the old file.

### Apply changed IDs

If 20 of 1,000 policies changed, pass just those 20 in `changed`, a map from ID to the latest
policy. Put deleted IDs in `removed`, a slice of strings. The other policies stay indexed.

{{example:search-cache-events}}

For a single policy, use `index.Add(ctx, map[string]*policy.Policy{doc.Id: doc})`. A nil or
empty map makes no changes. Use `index.Remove("tour", "fee")` to delete two policies.
No arguments, repeated IDs and missing IDs need no special handling.

Group related edits to avoid repeated Scorch commits and segment merges. Each `Add` checks
all changed documents before inference and sends distinct missing inputs to the embedder in
one batch. Choose a batch size that fits your embedder. A search can still use the previous
publication during preparation. It can wait during publication. A native transaction already
in progress can finish even if the context expires.

Each call publishes separately. If a search must see insertions and deletions together, use
one `Sync` with all 1,000 current policies. Any ID missing from `Sync` is removed.

### Reconcile the full catalog

Use the same setup on an initial build and for periodic reconciliation. Here `policies`
contains every current policy. Call `index.Sync(ctx, policies)` again on the same index
after a missed update.

{{example:search-cache-sync}}

A policy with one paragraph and one synthetic query needs two embeddings on the first build.
Change the paragraph and Gent computes one embedding. The query keeps its vector and gets
the new snippet. A repeat with the same policies skips all adapter conversions, chunking,
document inference and cache writes when fingerprints match.

There is no transaction across the two engines. A write can succeed for one source and fail
for another. A failed update identifies the source. Retry `Sync` with the latest full catalog.
A successful retry of a subset cannot certify other IDs after a partial write. Only a full
reconciliation gives the sources a common publication ID again.

### Define what changes a document

The built-in policy and tool adapters implement `DocumentFingerprinter`. A policy's ID,
full text and keywords affect lexical indexing. Its ID, full text and ordered synthetic
queries affect vector indexing. Only the body affects the earlier `ArticleChunks` adapter.

{{example:search-fingerprint}}

Include every derived field that affects indexed text, order, snippets or offsets. Use field
lengths or another unambiguous encoding. Without a fingerprint, `Sync` processes each supplied
document and can still reuse vectors for identical inputs. Change `ChunkingVersion` if you
change splitting, prefixes, overlap or fingerprint rules. A change to `WithFlatSnippetText`
also requires new chunk records. Matching embedding inputs can still reuse their vectors.

### Monitor storage and work

Read `IndexingStats()` on each source. `TotalDocuments` counts the published catalog.
`ProcessedDocuments` counts adapter calls. `RemovedDocuments` counts deleted IDs.
`ComputedEmbeddings` counts new vectors. Reuse includes identical inputs in the same build.
After a successful startup load, all documents and embeddings count as reused.

Scorch commits each batch with its fingerprints and publication ID. Gent checks the closed
index files on startup. After a worker exits without closing the index, Gent checks that the
loaded publication matches the latest committed one. A failed disk write can leave an edit
visible in Scorch memory. Gent closes that handle to prevent searches from seeing the edit.
Correct the storage problem and call `Sync` with the full catalog.

The vector cache writes a checksummed change log and syncs it to disk before returning.
Gent compacts it during later updates. Old records can remain on disk until compaction.
Keep space for both the old file and a replacement.
`MaxBytes` limits each vector file to 256 MiB by default. The chunk limit applies separately.
A crash during a write can require a rebuild from the source catalog.

`Sync`, `Add` and `Remove` return a required write failure directly. `FlatIndex.Swap` retains
its earlier behavior. A cache write failure can leave a usable in-memory replacement.
Check `stats.CacheError` and retry the write. A successful rebuild can also report the original
cache read error in that field.
