# Unchanged LoopData across 100 checkpoints

December 26, 2026. The baseline was Gent v0.25.0 (`39dae53`). Both builds ran the same
[benchmark](../../internal/core/checkpoint_benchmark_test.go) with storage v5. The new writer
can reuse a [component](saved-document-format.md#reuse-unchanged-checkpoint-components)
from the last accepted checkpoint.

## Stored bytes

One turn produced 100 batches. All main samples kept the same LoopData. The small control
was the JSON object `{}`. Both larger values were 10,240 bytes including the JSON quotes.
The repeated string contained one repeated letter. The mixed string used a fixed sequence of
pseudo-random characters from a 64-character alphabet. The default policy tries Snappy and
keeps it only when it saves enough space. The plain policy disables compression.

The last sample is a separate control. A test overlay used the mixed string and alternated
its first letter between A and B in every save callback. The writer must store each
changed value again, including when it equals the value two checkpoints earlier.

These totals count the complete batch documents, including their IDs. They exclude any
additional database columns. The default and plain cases use the same input.

| Sample | Old batch bytes | New batch bytes | Change |
| --- | ---: | ---: | ---: |
| Default `{}` | 819,718 | 819,715 | 0.0% |
| Default repeated | 423,604 | 367,664 | -13.2% |
| Default mixed | 1,857,102 | 381,560 | -79.5% |
| Plain `{}` | 844,159 | 844,159 | 0.0% |
| Plain repeated | 1,867,957 | 861,228 | -53.9% |
| Plain mixed | 1,867,961 | 861,229 | -53.9% |
| Default changed | 1,857,104 | 1,857,104 | 0.0% |

A separate count of the decoded batches found 100 complete bodies in v0.25.0 for both
large samples. The new writer saved one complete body and 99 references. Both versions
kept all 100 small values inline. The snapshot and view each retain the current checkpoint.
They still include the complete current value, so they do not need a previous batch.

The default policy compressed 2 of 100 mixed batches before the change and 100 afterward
in the count run. Removing the repeated body let the remaining tables meet the savings
threshold. All 100 repeated-letter batches already compressed well. Only three batches of
the small control compressed in either version. Many fell below the 8 KiB threshold for
trying compression. A small inline value can therefore yield a larger archive than a
reference in a batch just large enough to compress.

## Standalone bytes

Each row gives the sizes of the latest RunStateSnapshot and the full RunView for that sample.

| Sample | Old snapshot | New snapshot | Old view | New view |
| --- | ---: | ---: | ---: | ---: |
| Default `{}` | 5,565 | 5,561 | 20,225 | 20,245 |
| Default repeated | 6,249 | 6,249 | 21,009 | 20,937 |
| Default mixed | 19,893 | 19,889 | 34,261 | 34,169 |
| Plain `{}` | 15,366 | 15,365 | 45,517 | 45,517 |
| Plain repeated | 25,603 | 25,604 | 55,753 | 55,755 |
| Plain mixed | 25,604 | 25,604 | 55,757 | 55,756 |
| Default changed | 19,897 | 19,893 | 34,993 | 34,241 |

## Time and allocations

Each operation covers all 100 batches. Time is elapsed milliseconds. Memory is the sum of
Go allocations in MiB during the operation. A live run can release many of these allocations
before the operation ends. The benchmark does not measure peak or retained heap size.

| Sample | Step | Old ms | New ms | Change | Old MiB | New MiB | Change |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Default `{}` | save | 45.5 | 45.0 | -1.2% | 16.0 | 15.9 | -0.9% |
| Default `{}` | replay | 87.8 | 88.4 | +0.6% | 34.1 | 34.2 | 0.0% |
| Default repeated | save | 89.8 | 52.2 | -41.8% | 25.7 | 17.3 | -32.7% |
| Default repeated | replay | 124.8 | 96.2 | -22.9% | 40.6 | 35.9 | -11.7% |
| Default mixed | save | 84.2 | 54.5 | -35.3% | 26.1 | 17.4 | -33.4% |
| Default mixed | replay | 116.7 | 99.4 | -14.8% | 38.2 | 35.9 | -5.9% |
| Plain `{}` | save | 46.3 | 44.4 | -4.1% | 15.9 | 15.8 | -1.0% |
| Plain `{}` | replay | 88.0 | 87.8 | -0.3% | 34.0 | 34.0 | 0.0% |
| Plain repeated | save | 83.5 | 50.1 | -40.1% | 23.9 | 16.4 | -31.6% |
| Plain repeated | replay | 116.0 | 95.2 | -18.0% | 38.1 | 34.3 | -9.9% |
| Plain mixed | save | 84.8 | 48.7 | -42.5% | 23.9 | 16.3 | -31.7% |
| Plain mixed | replay | 115.9 | 97.6 | -15.7% | 38.0 | 34.3 | -9.8% |
| Default changed | save | 84.2 | 78.0 | -7.4% | 26.0 | 24.9 | -4.5% |
| Default changed | replay | 119.3 | 121.2 | +1.5% | 38.2 | 38.2 | 0.0% |

Save runs a real Runner with a local loop and a Recorder that calls `CodecRegistry.Marshal`
on each batch. Replay creates a fresh RunView, decodes each document and calls `Apply`.
The measurement excludes network calls, database work and encoding the separate snapshot
and view. For the main samples, the application returns prepared JSON on each call to
`SaveCheckpointState`. Gent still calls this method for every checkpoint. Applications
that build JSON on each call still pay that cost.

The default mixed sample took 82.0–86.9 ms to save before the change and 51.3–59.4 ms
after it. Replay times overlapped at 112.5–123.2 ms and 91.2–120.6 ms. Replay allocated
5.9% fewer bytes in 0.5% more allocations. The changed control had no storage savings.
Its median replay time rose by 1.5%, with overlapping ranges of 112.8–123.6 ms and
116.7–128.6 ms. These measurements do not predict a latency change for every run.

For large plans that seldom change, store frequently changing data in a separate checkpoint
component when that fits the application. A timestamp in the same JSON object as the plan
causes Gent to save that whole object on every change.

## Method

Both binaries used Go 1.24.10 on Linux amd64, AMD Ryzen 7 5800HS. A Go overlay supplied
the v0.25.0 sources to the same benchmark. Seven pairs ran in alternating order, with
six operations per timed sample. The tables show medians. Each process recorded one
archive for size and replay measurements per sample. Run IDs and times vary. Small
differences can come from measurement noise or compression of these fields.

Across all 12 main cases, median total process CPU time was 8.72 s for v0.25.0 and
7.01 s for the new writer. This counts user and system time for one benchmark process,
including setup and benchmark control. It excludes compilation and the separate control
that changed on every save.

Run this command once per build in each pair for the main cases.

```sh
GOMAXPROCS=4 GOMEMLIMIT=600MiB go test ./internal/core -run '^$' \
  -bench '^BenchmarkCheckpointMemory$' -benchmem -benchtime=6x -count=1 -timeout 300s
```
