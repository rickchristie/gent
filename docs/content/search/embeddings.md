Local embeddings are optional. Basic agent execution and provider calls do not need ONNX libraries.
Native embedding support needs CGO, the tokenizer library, and a compatible ONNX Runtime library.

## Prepare the runtime

From the checkout, use the CLI to inspect supported model configurations:

```bash
go run ./cmd/gent model list
```

The CLI also provides `setup onnx` and `model download <name>`. These commands install libraries or
download model files. Read the command output for the exact paths and configuration. A CGO-disabled
build reports local ONNX support as unavailable instead of silently using another embedder.

## Create the embedder

`config` is the selected `common.ModelConfig`. `modelPath` and `tokenizerPath` point to its local
files.

{{example:embedder-create}}

## Embed text and queries

{{example:embedder-use}}

The caller must close the embedder after all queries and indexes have stopped using it.
MaxConcurrency bounds active inference. NumThreads sets the ONNX session's thread use. TokenCounter
and MarkdownChunker support token-aware document chunks.

## Handle oversized inputs

Gent disables the tokenizer's length cutoff and keeps the model's padding. `TokenCount`
counts the supplied text with special tokens and excludes padding. The model adds its
query or passage prefix during embedding. Use `MarkdownChunker.ChunkForEmbedding` with
the actual embedder to prepare documents.

`EmbedQuery`, `EmbedText` and `EmbedTextBatch` reject a complete input that exceeds the
model capacity. Check `errors.Is(err, search.ErrInputTooLong)`. A batch error gives the
zero-based input index and returns no vectors. Split the passage or revise the query.
An unsuccessful `FlatIndex.Add` or `Swap` preserves the previous index. Gent also rejects
invalid UTF-8 and embedded NUL bytes before passing text to the native tokenizer.

## Use another embedding service

Implement Embedder's query, text, batch, dimension, token-count, and Close methods. Implementations
must support concurrent calls and reject oversized inputs. Implement `search.PassageCounter`
if the service adds a document prefix. Count all tokens after combining the prefix with the
text. Query preparation can differ from document preparation. The tests use
a deterministic embedder for ranking contracts and configured local fixtures for ONNX.
