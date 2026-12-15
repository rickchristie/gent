# Preparing a recorder save

The Runner must fix the receipt before calling `Recorder.Save`. The receipt covers a typed
batch with an empty `BatchId` and its local text definitions. The stored document includes
the final ID. It also has type tables, a document digest and optional compression.

Gent now gives the first writer of the original read-only batch on the Runner's registry
exclusive use of the typed values and text definitions. The writer fills the ID and builds
the document as usual. The registry removes the entry when the writer claims it or when
`Save` returns. This also benefits recorders that call `Marshal(batch)` directly.

A different registry, a copy, a second writer or a custom codec for the whole batch needs
a fresh encoding. Replay still computes the receipt independently. A RunStateSnapshot has
its own retained history and text definitions. It must support recovery without the archive.
Gent encodes it separately, only when selected.

## Measurement

The baseline was the working tree at `724e023` with the earlier local changes, immediately
before this work. Each comparison used six alternating pairs of the baseline and the new
build. The host ran Go 1.24.10 on Linux amd64 with a Ryzen 7 5800HS, `GOMAXPROCS=3` and
`GOGC=300`. Each sample used `-benchmem -benchtime=1s -count=1`.

[BenchmarkBusinessPersistence](../../internal/footprint/workload_test.go) runs a ReAct loop
with a local model, a tool, 100 answer chunks per turn and seven saves per turn. It keeps a
RunStateSnapshot on the first batch and every fourth batch after that. It excludes network
and database time. One operation is a complete conversation.

The first comparison left the recorder unchanged. The second used a temporary Go test
overlay to call `PrepareSave` on the same batches. To keep the original capture schedule,
the overlay passed interval 1 on the selected batches and 0 on all others. This workload
has no compaction. An application can normally use a single event interval throughout.

The table gives medians. Memory is total bytes allocated per conversation, in decimal MB.
It does not measure peak live memory.

| Recorder | Turns | Allocated MB | Allocations | Elapsed ms |
| --- | ---: | ---: | ---: | ---: |
| Original | 1 | 15.08 | 192,556 | 47.75 |
| Same recorder with reuse | 1 | 13.78 | 173,989 | 42.44 |
| Original | 10 | 210.73 | 2,395,378 | 625.24 |
| Same recorder with reuse | 10 | 192.75 | 2,155,397 | 604.62 |
| Original in second comparison | 1 | 15.08 | 192,546 | 47.92 |
| PrepareSave | 1 | 13.83 | 174,004 | 44.77 |
| Original in second comparison | 10 | 211.57 | 2,395,426 | 655.80 |
| PrepareSave | 10 | 191.42 | 2,155,448 | 577.11 |

Over ten turns, `PrepareSave` reduced allocated bytes by 9.5% and allocations by 10.0%.
The elapsed ranges overlapped at 542–674 ms before and 502–606 ms after. The samples do
not establish a reliable speedup.

In the second comparison the 70 stored batches totaled 816,096 bytes before and 815,946
after at the median. The last RunStateSnapshot measured 14,445 and 14,461 bytes. Fresh run
IDs and timestamps vary. [The recorder tests](../../prepare_save_test.go) compare exact
documents for the same batch and capture, including plain and compressed storage.
