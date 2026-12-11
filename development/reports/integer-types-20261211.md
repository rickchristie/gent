# Gent integer types

Gent supports 64-bit systems. A Go `int` covers the full signed 64-bit range on those systems.

| Public API | Integer type |
| --- | --- |
| Event positions, receipts, history order, call sequences and genttest cursors | `int` |
| Snapshot intervals, image limits, compaction thresholds and search array positions | `int` |
| Counter increments, lifetime and turn totals, and both maps in `ContextRuntime` | `int` |
| `AttachmentRef.SizeBytes` and download progress in `common` | `int` bytes |
| Trace duration fields and the duration totals in `trace.RunStats` | `int` milliseconds |

An application can compare an attachment size with `len(data)`, pass two `int` parameters to a
download callback, or add token totals without a conversion. A 3 GiB file, a count of 3 billion
and a 30-day duration in milliseconds all fit.

## Approved unsigned fields

The repetition detector retains two private fields. `exactHashes` uses the full unsigned output
of FNV-1a as a map key. `simHashes` uses all 64 fingerprint bits to compute Hamming distance.
Both use `uint64` directly with Go's hash and bit-count operations. The blocks
`8508614f6628861e` and `54dd7e30ffbb2dfd` have the same low 32 hash bits and different high bits.
The regression test verifies that they remain distinct.

## Storage and external APIs

V4 receipts cover the original type declarations. The codec writes and reads signed 64-bit
attachment sizes and counter values, and unsigned event positions, using those declarations.
It checks that an unsigned position fits before it sets the Go field. The compaction trigger
also keeps its saved counter baseline in the released type. Application data retains its declared
type, including unsigned values above `math.MaxInt`.

ONNX input tensors and dimensions require signed 64-bit integers. Tokenizers return unsigned
32-bit IDs. Gent converts values where it calls those APIs. The same rule applies to HTTP
content lengths, I/O byte limits, and the millisecond value returned by `time.Duration`.
