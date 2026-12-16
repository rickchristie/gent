# Incremental FlatIndex measurements

An application can keep passing its complete catalog to `Swap`. The cache avoids work at two
levels. A document fingerprint permits reuse of all its prepared chunks. A SHA-256 digest of
each exact embedding input permits reuse across document edits, moves and duplicate passages.
Snippets and byte offsets belong to each occurrence. They can change independently of the vector.

## Full catalog with local inference

One run on Linux amd64 used Go 1.24.10, a Ryzen 7 5800HS, `GOMAXPROCS=2` and the local
384-dimensional `multilingual-e5-small` model with two ONNX threads. The benchmark ran at
low priority alongside other tests. These are observations on that host. Production timings
depend on the machine, document structure, tokenizer, model and storage.

The corpus contained 427 generated documents and 5,979 distinct passages. Each passage
started with its number and used repeated English sentences and padding. The model tokenizer
counted 1,400,000 tokens including passage prefixes and special tokens. Each document had
14 passages, except one with 15. The adapter split on passage boundaries and checked the
token count of each input. The chunk limit was 25,000.

| Operation | Documents chunked | Embeddings computed | Elapsed | Go allocation |
| --- | ---: | ---: | ---: | ---: |
| First build | 427 | 5,979 | 598.42 s | 2,223.09 MiB |
| Restart | 0 | 0 | 30.99 ms | 36.31 MiB |
| Unchanged refresh | 0 | 0 | 5.91 ms | 5.92 MiB |
| Edit one passage | 1 | 1 | 117.86 ms | 7.47 MiB |

The timer covered opening the cache when needed, creating the vector index, and calling
`Swap`, including the file write when needed. Go allocation is the change in
`runtime.MemStats.TotalAlloc`. It excludes native ONNX memory and cannot measure peak memory.
The two processes took 2.14 s and 1.48 s to construct and warm the model separately.
Corpus preparation, loading the source documents, and query execution were outside the timer.

A second process opened the saved cache. The full ranking, scores and snippets matched
the first process. Both restart and refresh skipped all document tokenization. An edit
to one passage required one embedding and left the earlier index searchable. The new file
contained 15,066,010 bytes. The OS could retain file pages between the two processes.

### Corpus recipe

Number the passages from 0 through 5,978. Assign passage `j` to document `j % 427`. Start
with `Policy <j>. ` and repeat `The rent is due on the first day of each month. ` 12 times.
Append `the ` until the tokenizer counts 235 tokens for the first 914 passages and 234 for
the rest. Count the document prefix and special tokens. Join each document's passages with
`|` and fingerprint the joined string with SHA-256. Save the generated inputs so a restart
can load them without using the tokenizer. Each passage supplies one chunk with its text
as the snippet. Change the first `The rent` in document 0 to `My rent` for the edit. Gent
prepared all 15 passages in that document and reused 14 of its vectors.

## Trade-offs

A changed catalog replaces one checksummed file. This bounds the retained data and permits
recovery after an interrupted write. A one-passage edit still writes the current catalog.
Allow space for both files during a replacement. An unchanged catalog needs no file write.
Loading the file reads and verifies the bytes before allocating vectors. A model change or
a damaged file can require a full rebuild. Track `IndexingStats.CacheError` and the work counts.

The ONNX constructor hashes the loaded model and tokenizer once, even without a cache.
It does this before releasing the bytes because a later swap can see a new file at the same path.
The application supplies its own fingerprint fields and versions for custom processing.
Only `FlatIndex` uses this cache. A separate four-process test with Bleve and ONNX also
verified identical fused results on restart and correct removal after deletion.

## Repeatable benchmarks

Run these commands from the repository after local model setup.

```sh
go test ./search -run '^$' -bench '^BenchmarkFlatCache$' -benchmem -benchtime=3x -count=3
go test ./search -run '^$' -bench '^BenchmarkFlatCacheOnnx$' -benchmem -benchtime=1x -count=3
```

[The catalog benchmark](../../search/flat_cache_benchmark_test.go) checks the same document
and chunk counts with a cheap deterministic embedder. It measures cache costs without neural
inference. [The ONNX benchmark](../../search/flat_cache_onnx_test.go) uses the installed
model on 32 documents and 128 passages to keep repeated runs practical. Both check the
number of adapter calls and embeddings per operation. The restart case opens a fresh cache
handle. The edit case alternates two versions of one passage. Model setup is outside the timer.

With the cheap embedder, the median of three runs of three operations was 12.39 ms without
a cache, 72.43 ms for a first build, 37.13 ms to reopen, 10.90 ms for a refresh and 51.06 ms
for one edit. The synthetic vectors are deliberately cheap to compute. The comparison
shows the file cost can exceed the cost of recomputing very cheap embeddings. Use the
cache when avoiding inference justifies that cost.
