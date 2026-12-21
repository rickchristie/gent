# Persistent search indexes and incremental updates

Measurements on December 21, 2026 used Go 1.24.10 on Linux amd64, a Ryzen 7 5800HS,
`GOMAXPROCS=3` and a local filesystem. Other tests ran on the host. These times describe the
test workloads. Measure the production catalog, model and volume before setting a startup budget.

## Local model and separate processes

A Go program used the public policy adapters and the local 384-dimensional
`multilingual-e5-small` model, two ONNX threads and two inference slots. It configured
the keyword and vector indexes with weights 0.4 and 0.6. It created the model before timing.
Each startup measured both constructors, opening the vector cache, `FusedIndex.Load` and a
complete `Sync` on a miss. Source generation, model startup, search and shutdown were outside
the timer. Each row is one observation. Go allocation excludes native memory.

| Operation | Lexical conversions | Documents chunked | New vectors | Time | Go bytes |
| --- | ---: | ---: | ---: | ---: | ---: |
| Cold start | 100 | 100 | 200 | 2,367 ms | 12,825,136 |
| New process, same catalog | 0 | 0 | 0 | 10.92 ms | 1,151,872 |
| Edit one body, keep its query | 1 | 1 | 1 | 15.20 ms | 438,536 |
| Restart after edit, insert and delete | 0 | 0 | 0 | 11.06 ms | 1,165,552 |
| First sync with a v0.21.0 vector file | 100 | 0 | 0 | 23.40 ms | 6,761,504 |
| Restart after upgrade | 0 | 0 | 0 | 4.65 ms | 1,152,496 |

An earlier probe before the stable term and highlight ordering changes measured 1,838 ms
cold, 4.07 ms warm and 20.55 ms for the edit. Both probes reused the same number of vectors.
Background load differed. These timings do not isolate the cost of the ordering changes.

To reproduce the corpus, number policies from 0 to 99. Use IDs like `lease-002`, keywords
`visit` and `opening`, and one synthetic query per policy. For number 2 use
`Can I visit apartment 2?` and the body
`Apartment 2 is available on Tuesday. The rent is 752 per month.` Add 750 to the number for
the monthly price. Search for `rent Tuesday` with a limit of 100. Append ` Updated price.`
to the body of `lease-001`. Add ID `new` with the text
`Rent can be paid at the Tuesday visit.` and remove `lease-000`.

The writer exited without closing the indexes after the last removal. A separate reader
loaded 199 vectors. All 100 results matched the writer's JSON, including ranking, scores,
snippets, offsets and source metadata. This checks a process exit after successful writes.
An interrupted write can require a full reconciliation.

The upgrade probe first used the published v0.21.0 writer. That format cannot certify
readiness because single-document changes were absent from the file. The first full sync
reused every compatible vector. A regression test uses a smaller fixed file produced by
the same release. It checks that the vectors are searchable on the first sync and on restart.

## Controlled comparison

The repository benchmarks use 500 documents and four distinct passages per document.
A deterministic 384-dimensional embedder isolates index work from inference time. The
lexical engine uses Bleve. Both adapters fingerprint the full input. An edit changes one
passage per affected document. Each sample starts with the same catalog and changes it once.

```sh
GOMAXPROCS=3 go test -p 1 ./search -run '^$' -bench '^BenchmarkCatalogLifecycle$' \
  -benchmem -benchtime=1x -count=5 -timeout 300s
GOMAXPROCS=3 go test -p 1 ./search -run '^$' -bench '^BenchmarkSearchDuringSync$' \
  -benchmem -benchtime=100x -count=5 -timeout 300s
```

Each table entry is the median of five runs. Times include the file sync on a persistent
update. Cold and warm times include index construction. All rows exclude shutdown.
File growth counts the change in logical file sizes, excluding the clean-close checksum.
A database can overwrite pages in place. File growth does not measure physical disk traffic.
Go bytes are allocated bytes per operation. They do not measure peak or retained memory.

| Persistent operation | Convert | Chunk | Embed | ms | Go bytes | Allocations | File growth |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Cold | 500 | 500 | 2,000 | 90.226 | 18,203,080 | 270,363 | 4,288,288 B |
| Warm | 0 | 0 | 0 | 24.466 | 8,265,696 | 26,145 | 0 B |
| Unchanged | 0 | 0 | 0 | 0.608 | 49,640 | 1,018 | 0 B |
| One edit | 1 | 1 | 1 | 3.751 | 201,560 | 1,573 | 1,945 B |
| Five edits (1%) | 5 | 5 | 5 | 7.186 | 1,559,352 | 3,223 | 9,053 B |
| Add | 1 | 1 | 4 | 3.434 | 445,336 | 671 | 6,648 B |
| Remove | 0 | 0 | 0 | 2.628 | 104,216 | 531 | 170 B |

| In-memory operation | Convert | Chunk | Embed | ms | Go bytes | Allocations |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Cold | 500 | 500 | 2,000 | 45.299 | 21,809,904 | 314,526 |
| Unchanged | 0 | 0 | 0 | 0.616 | 48,736 | 1,005 |
| One edit | 1 | 1 | 1 | 1.576 | 110,832 | 1,808 |
| Five edits (1%) | 5 | 5 | 5 | 4.246 | 1,388,584 | 5,042 |
| Add | 1 | 1 | 4 | 1.670 | 254,088 | 1,084 |
| Remove | 0 | 0 | 0 | 0.368 | 51,648 | 919 |

Persistence adds work to updates. A single edit took 3.46–4.24 ms with storage and
1.18–3.76 ms in memory. Both unchanged paths scan the IDs and compute fingerprints.
Their timing ranges overlap. Several edits can require a new vector slice. Compaction
can write a complete replacement file during a later update.

## Search during synchronization

The latency benchmark runs 100 searches per sample against the published catalog. One
case holds a writer inside the first embedding call for a changed passage. This tests
whether readers wait for inference. It excludes CPU competition with a running model and
the final publication lock. The numbers are averages per search within each sample.

| Writer state | Median | Sample range | Go bytes | Allocations |
| --- | ---: | ---: | ---: | ---: |
| Idle | 2.450 ms | 2.193–2.673 ms | 546,676 | 6,199 |
| Waiting inside inference | 2.429 ms | 2.294–2.635 ms | 546,739 | 6,199 |

All searches completed before the writer was released. The overlap in the samples limits
what can be inferred about a small latency difference.

## Correctness checks

A differential test uses fresh in-memory builds as the reference. It compares all results
from the lexical, semantic and fused indexes after changes and restarts. It checks each
score, source contribution, snippet and location. It also runs with snippets disabled
and a small result limit. Concurrent readers must see complete results from either catalog.

This test caught two sources of variation. A match in both a keyword and the body could
select a different fragment. The sum of term contributions could change the last digits
of a normalized score. Gent now orders fields and terms before those operations. A separate
test with the local ONNX model changes a keyword, a synthetic query and a body independently.

The restart tests stop a worker without cleanup after one or both commits. A partial pair
must require a full sync. Other tests remove a source, exhaust the file budget, truncate
a multi-record file at every byte and flip one bit at every position. The update fuzz test
also compares each live and reopened catalog with a fresh build.

```sh
go test ./policy -run '^TestPolicy(SyncMatchesRebuild|ReadDuringRefresh|RestartWithLocalModel)$'
go test ./search -run '^Test(CatalogWorkerExit|FlatJournal.*|MissingSearchSource)$'
go test ./search -run '^$' -fuzz '^FuzzFlatCatalogUpdates$' -fuzztime=45s -timeout 300s
```
