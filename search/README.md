# Search Package

Generic search infrastructure for semantic vector search with ONNX, BM25 full-text search with
Bleve, and hybrid fused search.

## Setup

### 1. Install the CLI

Run these commands from the Gent checkout or a Go module that uses Gent. Go selects the CLI and
the library from the same Gent version, so both use the same model catalog.

```bash
go install github.com/rickchristie/gent/cmd/gent
printf '\nexport PATH="%s:$PATH"\n' "$(go env GOPATH)/bin" >> ~/.bashrc
source ~/.bashrc
```

`go install` writes `gent` to `$(go env GOPATH)/bin`. Add that directory to your shell profile
once so future terminals can run `gent`. Use `~/.zshrc` instead of `~/.bashrc` if you use zsh.

### 2. Install native CPU libraries

```bash
gent setup onnx
source ~/.bashrc  # or ~/.zshrc, then restart terminal
```

`gent setup onnx` installs `libtokenizers` and ONNX Runtime to `~/.gent/lib/`. When you accept
the profile update prompt, it appends these ONNX library paths to `~/.bashrc`:

```bash
export CGO_LDFLAGS="-L$HOME/.gent/lib"
export LD_LIBRARY_PATH="$HOME/.gent/lib:$LD_LIBRARY_PATH"
```

If you decline the prompt, add those lines manually, then run `source ~/.bashrc` or restart your
terminal. Use `~/.zshrc` instead of `~/.bashrc` if you use zsh.

### 3. Download an embedding model

```bash
gent model list
gent model download multilingual-e5-small
```

`gent model list` shows the downloadable models and their runtime configurations. A model can
support several configurations, such as full-size and Matryoshka-truncated vectors.

## Usage

```go
package main

import (
    "fmt"
    "path/filepath"

    "github.com/rickchristie/gent/common"
    "github.com/rickchristie/gent/search"
)

func newEmbedder() (search.Embedder, error) {
    cfg := common.FindConfig("multilingual-e5-small")
    if cfg == nil {
        return nil, fmt.Errorf("unknown embedding config: %s", "multilingual-e5-small")
    }

    dir, err := common.ModelDir(cfg.Model.Name)
    if err != nil {
        return nil, err
    }

    return search.NewOnnxEmbedder(*cfg, search.OnnxOptions{
        ModelPath:      filepath.Join(dir, cfg.Model.ModelFile),
        TokenizerPath:  filepath.Join(dir, "tokenizer.json"),
        NumThreads:     4,
        MaxConcurrency: 4,
    })
}
```

The `gent model download <model-name>` command prints the exact `common.FindConfig` and
`search.OnnxOptions` snippet for the downloaded model.

### Keep the entire passage

In a chunk adapter, pass the supplied counter directly to the chunker. This lets Gent count
the model's passage prefix and special tokens together with the metadata and source text.

```go
chunker := search.MarkdownChunker{MaxTokens: maxTokens}
return chunker.ChunkForEmbedding(markdown, "Policy: refunds\n", counter)
```

`ChunkSize` overrides the preferred size. An unbroken passage can exceed this target.
The model capacity is a hard limit. The chunker splits longer passages on UTF-8 boundaries.
If required context leaves no room, shorten the metadata or heading. Use `Chunk` for general
text splitting without a model capacity check.

The ONNX embedder rejects oversized passages and queries. Check
`errors.Is(err, search.ErrInputTooLong)`. Batch errors identify the zero-based input index.
An unsuccessful `FlatIndex.Add` or `Swap` leaves the published vectors intact.

### Limit catalog size before embedding

Pass `search.WithMaxChunks(limit)` to `search.NewFlatIndex` to set a total chunk budget.
`Swap` checks the catalog before the first embedding request. It uses each adapter result once,
so documents need no temporary chunk field. Check `errors.Is(err, search.ErrChunkLimitExceeded)`
to detect an oversized catalog, including through `FusedIndex.Swap`. Read `index.ChunkCount()`
for the number of chunks in the published vector index. See the
[policy catalog example](../docs/content/search/documents.md#limit-chunks-before-embedding).

### Reuse document embeddings

Bleve uses Scorch in memory and on disk. Use
`WithBlevePersistentCache(BleveCacheConfig{Path: words, IndexVersion: "v1"})` for disk storage.
Open one `FlatIndexCache` for vectors and pass it to `WithPersistentCache(cache)`. Use private
local directories. Close the Bleve index and cache when finished. In-memory indexes need no
storage options. Close an in-memory Bleve index to stop its worker.

- `loaded, err := index.Load(ctx)` restores a compatible catalog without source documents
  or inference. A fused load requires the same publication on every built-in source.
  An index from another keyword engine gives a cache miss. Rebuild it with a full `Sync`.
- `index.Sync(ctx, docs)` reconciles the full catalog. Nil is an error. An empty map clears it.
- `index.Add(ctx, changed)` accepts a map from ID to document. It inserts or replaces only
  those IDs. For one document, use `index.Add(ctx, map[string]Article{id: article})`.
- `index.Remove("a", "b")` or `index.Remove(ids...)` deletes only those IDs. Missing IDs,
  repeated IDs and empty updates are safe. A nil or empty map passed to `Add` does nothing.

Group related edits in one call. Gent can commit them in one Scorch batch and send the
distinct missing inputs to the embedder together. One vector journal record covers the
changes, with periodic compaction to reclaim old records. If inserts and deletions must
appear together, send the complete catalog to `Sync` instead of making two calls.

After a partial failure, retry `Sync` with the full source. Each source can reuse its own
successful work. A `DocumentFingerprinter` avoids unchanged conversions and chunking. A vector
can serve identical embedding inputs. Read each source's `IndexingStats()` for the counts.
Bleve sorts by descending score and then ascending document ID before the result limit.
If a query matches several indexed fields, Gent uses field name order to select the first
available highlight and the first matching location. Ranking uses a stable term order.
The application decides when data is fresh and checks access before disclosing a result.
See [setup and recovery](../docs/content/search/documents.md#reuse-embeddings-across-restarts).

### Build context around a search match

Use `SearchResult.SnippetLocation.Start` as a UTF-8 byte offset into the same document
version used for indexing. To bound context by character count, walk UTF-8 characters
backward and forward from that offset.

- For a Bleve match, the offset points to a matched term. Gent selects the first occurrence
  by field name, array path, then start byte. The path is a slice of zero-based Go indexes
  (`[]int`), from the outermost array to the innermost. An empty path denotes a scalar.
  The display highlight is selected separately and can cover a different occurrence.
- For a FlatIndex result, the field is empty. The offset points to the winning chunk's snippet
  in the adapter's canonical source. Supply `Chunk.SnippetOffset` when you know its start.
- Fusion carries the location and display text from the same winning result. If sources have
  equal weighted scores for that document, the first source by name supplies both.

By default, callers can show the snippet if there is no usable offset. A matched term can
have a location even when Bleve has no stored text to highlight.

If you read the current document to build an excerpt, pass `search.WithBleveSnippetText(false)`
and `search.WithFlatSnippetText(false)` to the respective constructors. Bleve skips highlighting
and the ID fallback. FlatIndex omits the snippet and its embedding text fallback from vectors
and new cache files. Results keep the winning location and score with an empty `Snippet`.
See the [example](../docs/content/search/documents.md#build-snippets-from-current-content).

### Post-processing Hook

Some models need custom post-processing between pooling and L2 normalization. This is configured
on `common.ModelConfig`, not `search.OnnxOptions`. Built-in configs already set the right
post-processing for registered models such as `nomic-embed-text-v1.5`.

```go
base := common.FindConfig("nomic-embed-text-v1.5-768d")
if base == nil {
    return nil, fmt.Errorf("unknown embedding config")
}

cfg := *base
cfg.PostProcess = func(v []float32) []float32 {
    v = common.LayerNorm(v)
    return v[:256]
}
```

## Running Tests

Run the full repository suites from the repository root after changes:

```bash
go test ./... -count=1 -timeout 300s
CGO_ENABLED=0 go test ./... -count=1 -timeout 300s
go test -race ./... -count=1 -timeout 300s
```

Native integration tests use the models installed in `~/.gent/models/`. Install ONNX Runtime with
`go run ./cmd/gent setup onnx`, then download each model you want to test. These commands verify
the Bekko configuration with real embeddings.

```bash
go run ./cmd/gent model download bekko-embedding-v1-a8m
go test ./search -run '^TestOnnxEmbedder_AllModels$/^bekko-embedding-v1-a8m$' -count=1 -timeout 300s
```

A native test skips a model if its files or ONNX Runtime are missing. The CGO-disabled suite covers
the portable code and the result for an unavailable embedder.

### Quantized inference on CPUs without VNNI

The registry includes full-range INT8 models, including `model_qint8_avx512_vnni.onnx`.
ONNX Runtime's default U8S8 matrix multiplication can saturate on AVX2/AVX512 CPUs without
VNNI, producing incorrect embeddings even when model downloads and library setup are correct.
The embedder enables `session.x64quantprecision=1` so ONNX Runtime uses its U8U8 conversion
on affected CPUs. This preserves the quantized weights and uses a slower, accurate kernel;
ONNX Runtime leaves unaffected CPUs alone. See the [ONNX Runtime quantization guidance][quantization].

[quantization]: https://onnxruntime.ai/docs/performance/model-optimizations/quantization.html

`TestOnnxEmbedder_QuantizedMatMul` uses a 460-byte checked-in model with a known integer result
to catch this overflow independently of downloaded model weights. Regenerate it with
`go generate ./search` from the repository root. The Go generator uses the existing protobuf
dependency, so no additional tooling is required. The test skips if ONNX Runtime is unavailable.

Real-model search quality checks should specify relevant policies, rather than unrelated
lower-ranked matches whose close scores can change with inference kernels. The cancellation
and loyalty policy tests request exactly their relevant results and still compare the full
response. Deterministic policy unit tests also verify complete responses with multiple results.

### ONNX Runtime Resolution Order

1. `search.OnnxOptions.OnnxLibraryPath`.
2. `GENT_ORT_LIB` environment variable for CI or containers.
3. `~/.gent/lib/`, the default location installed by `gent setup onnx`.
4. ONNX Runtime default library resolution.

## Container / CI

The setup command is interactive. For CI and containers, prefer installing native libraries into a
known location and setting `GENT_ORT_LIB` explicitly.

```dockerfile
COPY libtokenizers.a libonnxruntime.so.1.24.4 /usr/local/lib/
RUN ldconfig
ENV GENT_ORT_LIB=/usr/local/lib/libonnxruntime.so.1.24.4
```
