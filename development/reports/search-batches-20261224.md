# Batch updates in Gent search

For 20 known policy edits, pass a map with 20 entries to `Add`. The other 414 policies in
this test stayed indexed. For a list of deleted IDs, call `Remove(ids...)`. If the application
missed changes or needs to publish edits and deletions together, call `Sync` with the full
catalog. A single call can still fail between stores. Use a full `Sync` to repair that case.

## Twenty edits in a 434-policy keyword index

These are medians of five fresh processes for each operation on disk. The elapsed time ends
when the update returns. The write count includes the subsequent close.

| Operation | Gent v0.24.0 | Gent v0.25.0 | v0.24.0 writes | v0.25.0 writes |
| --- | ---: | ---: | ---: | ---: |
| 20 separate Add calls | 422.62 ms | 401.46 ms | 32.25 MiB | 33.40 MiB |
| One Add with 20 policies | unavailable | 14.98 ms | unavailable | 0.32 MiB |
| One Sync with 434 policies | 17.13 ms | 16.49 ms | 0.34 MiB | 0.32 MiB |

With v0.25.0, one `Add` took 14.46 to 18.20 ms. Twenty separate calls took 355.92 to
596.75 ms. Each separate change can cause a Scorch commit and a segment merge. One call
submits all 20 changes in one commit. The full `Sync` took 15.45 to 17.13 ms. Its range
overlaps that of the single `Add`. The application can avoid fetching the other 414 policies
when it knows which IDs changed. The benchmark excludes that database work.

## Build and search

These numbers come from the separate-call workload. Build allocation is cumulative Go
`TotalAlloc`. Closed size is the sum of logical file lengths.

| Measurement | Gent v0.24.0 | Gent v0.25.0 |
| --- | ---: | ---: |
| Constructor and first Sync on disk | 227.86 ms | 230.08 ms |
| Build CPU time | 313.17 ms | 312.53 ms |
| Build allocation | 88.19 MiB | 88.24 MiB |
| Closed size | 3.45 MiB | 3.45 MiB |
| Close after build and checks | 5.76 ms | 5.52 ms |
| Constructor and Load | 3.83 ms | 4.19 ms |
| Search p50 | 0.487 ms | 0.532 ms |
| Search p95 | 2.074 ms | 1.975 ms |
| In-memory build | 183.86 ms | 186.89 ms |
| In-memory search p95 | 1.907 ms | 1.993 ms |
| In-memory edits in 20 calls | 23.92 ms | 17.54 ms |

The build and search timing ranges overlap. The machine was shared. Even the same v0.24.0
code took longer for separate writes here than in the [Scorch comparison][scorch].
Use the paired samples in this report for the comparison between releases.

## Method and checks

I repeated the [original workload][scorch] with the same 434 synthetic policies, ten queries,
two logical CPUs, Go 1.24.10, Bleve v2.5.7 and local storage. I alternated the version order
and the order of the two bulk operations. The extra workload followed the full `Sync` setup
and built a map of only the 20 edits inside the timed section. Both bulk workloads skipped the
100 timed searches. The separate calls followed those searches. Writes use the difference in
Linux `/proc/self/io` `write_bytes`. This measurement excludes embedding and database access.

The initial ordered results at limits one and ten matched in all 35 processes. All 25 disk
runs reopened with the same final results and found all 20 edits. An independent check
compared 2,880 ordered keyword and fused results with v0.24.0 using default search filters.
The JSON matched byte for byte, including scores, snippets and UTF-8 locations.

## Fused search with a deterministic embedder

`BenchmarkCatalogLifecycle` uses 500 documents, four chunks per document and 384-dimensional
test vectors. Each edit changes one chunk. The table gives the median of five runs with
five operations each. The edit and sync cases each converted 20 documents and embedded
20 distinct inputs per operation. The deletion cases performed neither operation.

| Operation | Memory | Memory B/op | Disk | Disk B/op |
| --- | ---: | ---: | ---: | ---: |
| Add 20 edits | 0.96 ms | 409,017 | 20.92 ms | 3,473,904 |
| Sync all 500 with 20 edits | 2.37 ms | 1,556,452 | 21.41 ms | 4,280,857 |
| Remove 20 IDs | 0.16 ms | 12,164 | 13.20 ms | 1,289,587 |

Run this benchmark with two logical CPUs. The model is local and deterministic. A production
embedder can spend more time on inference.

```sh
GOMAXPROCS=2 go test ./search -run '^$' -benchmem -benchtime=5x -count=5 -timeout 300s \
  -bench '^BenchmarkCatalogLifecycle$/(memory|persistent)/(edit20|sync20|remove20)$'
```

[scorch]: bleve-scorch-20261224.md#measurement-details
