# Scorch in Gent search

Gent now selects Scorch for each Bleve index.
[Bleve v2](https://blevesearch.com/news/Bleve-v2.0.0-Released/) deprecated UpsideDown.
In the pinned Bleve release,
[`NewMemOnly`](https://github.com/blevesearch/bleve/blob/v2.5.7/index.go#L288-L316) still
selects it. Gent uses the same constructor for memory and disk. An empty path keeps the
segments in memory.

## Cost on a synthetic policy catalog

The table compares Gent v0.23.0 with the Scorch change. Both used Bleve v2.5.7 and the public
`PolicyBleveAdapter`. Values are medians of five processes per engine and workload on Linux
amd64, Go 1.24.10, a Ryzen 7 5800HS and local storage. Each process ran on two cores with
`GOMAXPROCS=2`. The first engine alternated between pairs.

| Disk index | UpsideDown | Scorch |
| --- | ---: | ---: |
| Constructor and first Sync | 3,366 ms | 203 ms |
| CPU time for the build | 3,601 ms | 314 ms |
| Go heap allocations during the build | 248.05 MiB | 88.23 MiB |
| Closed files | 16.00 MiB | 3.45 MiB |
| Close after build and result checks | 14.63 ms | 3.35 ms |
| Constructor and Load | 17.92 ms | 4.14 ms |
| Search p50 | 0.70 ms | 0.50 ms |
| Search p95 | 3.53 ms | 2.02 ms |
| 20 separate Add calls | 83.10 ms | 159.43 ms |
| Bytes written for separate calls through Close | 11.91 MiB | 16.59 MiB |
| One full Sync with the same 20 edits | 19.60 ms | 13.89 ms |
| Bytes written for one Sync through Close | 1.64 MiB | 0.34 MiB |

In v0.24.0, one `Sync` avoided repeated writes when the full catalog was available.
Each separate `Add` can write a segment and cause a merge. Starting in v0.25.0, applications
can send [only the edited documents in one call](search-batches-20261224.md).

In memory, the median build fell from 382 to 220 ms and search p95 from 8.11 to 2.30 ms.
The 20 separate edits took 25.14 and 26.99 ms. Their timing ranges overlapped.

### Measurement details

- Each build used 434 policies. One had one sentence. Each of the other 433 had 13 Markdown
  sections with repeated rent and lease terms, different payment amounts and two keywords.
  The repeated content can affect file size. These figures do not predict production latency.
- The disk workload built, checked results, closed, reopened and checked results again.
  After warm-up it timed 100 searches across ten queries with a limit of ten. The queries were
  `deposit`, `notice period`, `contract`, `deposit lease`, `pembayaran`, `renewal`, `sewa`,
  `coupon`, `visit` and `rent42`. The memory workload omitted the reopen steps.
- Both engines returned highlights, locations and score metadata. The timing runs disabled
  knee truncation and the confidence threshold to measure the same number of hits. The
  separate correctness comparison below used the default filters.
- Each edit appended ` voucher` to one of the first 20 bodies. The batch measurement used
  a fresh build and reopen, omitted the timed searches and called `Sync` with all 434 policies.
  Both disk workloads reopened again and found all 20 edits. The complete ordered results
  for the ten queries at limits one and ten matched across engines.
- Allocation is cumulative Go `TotalAlloc`. File size sums logical lengths. Bytes written use
  the change in Linux `/proc/self/io` `write_bytes` from the start of the edits through close.
  The measurements include Gent's cache checks. They exclude embedding and database access.

## Correctness and recovery

A separate comparison ran three policies through 12 queries at limits one and ten with
highlighting enabled and disabled. It checked both fresh and updated catalogs, including a
deletion. Disk cases also checked both catalogs after reopen. Ten builds per configuration
gave 2,880 matching comparisons. Each checked the complete ordered Gent results and the
weighted fusion of those hits with fixed semantic scores. The lexical weight was 0.4.

The ID tie break must run in Bleve before it selects the top hits. A later sort cannot recover
a document discarded at that boundary. `TestPolicyLexicalCutoff` checks the order, scores,
highlights and UTF-8 byte offsets through updates and reopen.

A real v0.23.0 disk index returned a cache miss and rejected a partial edit. A complete
`Sync` rebuilt the keyword index. It reopened with only the replacement document. Compatible
vector data can be reused independently. `TestOtherLexicalEngine` checks the fused case.

A forced segment write error exposed an unpublished edit to searches on the failed Scorch
handle. Gent now closes that handle before readers can see it. `TestScorchWriteFailure`
checks recovery from both a retained catalog and a missing one. `TestScorchSegmentDamage`
checks damaged and missing segments, including loss without a shutdown checksum.
