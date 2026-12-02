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

### Snippet Offsets and Context Expansion

`SearchResult.SnippetOffset` (`*int`) is an optional UTF-8 source byte position for context
expansion (`nil` when unavailable or ambiguous; `0` is a valid position at byte 0).

- `FlatIndex`: preserves `Chunk.SnippetOffset` (treating negative values as `nil`).
  `MarkdownChunker` sets `SnippetOffset` only when a chunk is a literal excerpt from original
  input without generated heading prefixes or overlap; custom adapters may set `Chunk.SnippetOffset`
  explicitly when they know a canonical source.
- `BleveIndex`: enables `IncludeLocations` and uses the earliest returned term start in the
  sole matched field. This anchor can precede the displayed highlight; it is not the snippet
  start. Multiple matched fields, array positions and missing term vectors leave it `nil`.
  Unlike highlighting, term locations do not require stored field text. The caller must know
  which source field it uses; a single returned location field does not make it the policy body.
- `WeightedLinearFuser`: carries `SnippetOffset` from the same winning source as `Snippet`.

```go
if res.SnippetOffset != nil {
	// Caller knows the single canonical source text for this result.
	start := *res.SnippetOffset
	before := doc.Body[:start]
	_ = before // Caller expands preceding/following context under its own token budget.
}
```

Gent does not attach a field name, array index, or chunk ordinal to `SnippetOffset`. Context
expansion belongs in the caller when the canonical source string is known.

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
