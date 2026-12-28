# Saved document format

This report describes the released v5 format and run schema 8 under
[D149](../../req-multi-turn.md#storage-compatibility-from-v5). The v5 reader rejects storage
v4 and earlier. The [approved v6 reset](../../req-multi-turn.md#storage-reset-to-v6)
supersedes this report's compatibility rules for the next implementation. The measurements
below cover earlier formats and do not describe the size of v5 runs.

## Run documents in v5

The v5 writer uses the same permanent version discriminator. Its `data` is an object with
`texts` and `tables`, or the Snappy encoding of that object. The integrity digest covers
`gent-saved-document:5`, a newline, and the exact JSON bytes of `data`. Each text definition is
keyed by the SHA-256 of its UTF-8 bytes. Equal bodies share a definition. Every occurrence keeps
its role, order, and source. Both native and structured content keep their concrete types.

A batch receipt covers its typed fields and its local definitions. A later batch can use text
already retained at the preceding accepted cursor. Checking its receipt uses only the batch.
Applying it resolves the references from that prefix before changing accepted state. A complete
RunView and a RunStateSnapshot each supply their own text. If execution has discarded a body,
a later turn that supplies it again can define it again. Compaction never removes archive history.

File bytes have a separate lifetime. Each reference has an upload UUID, a separate SHA-256 digest,
MIME type and byte count. The same upload can serve several authorized runs. A read
for a model request or a typed byte result checks the size and digest. Diagnostic reads and
replay need no file service. Reading one native response reconstructs its original JSON bytes,
including whitespace and escapes, and opens only files for that response.

Gent writes each integer field using its declared type. Positions are nonnegative `int`
values. A tool input has one registered name and version. The native JSON name is always
`encoding/json/RawMessage` even when Go uses a standard library alias. The v5 baseline
pins these names and receipts in the
[fixed runs](../../internal/multiturntest/testdata/storage/README.md).

### Reuse unchanged checkpoint components

The application still supplies complete state at every approved checkpoint. A callback can
change a nested value without changing its Go address. Gent therefore calls it every time.
The writer freezes the result and compares the saved bytes. It compacts JSON and applies the
same escaping as the saved envelope. It never decodes opaque application JSON into Go numbers
or sorts its fields. It can reuse immutable accepted bytes when the callback returns them again.

Only a SaveBatch can refer to a component in the previous accepted checkpoint. A slot is a
name in either `ContextCheckpoint.State` or `ContextCheckpoint.Extensions`. The latter includes
LoopData. A reference needs the same context, slot, extension contract, encoded type, declared
type, version and JSON payload. The writer leaves bodies under 128 bytes inline. A changed,
new or reintroduced component supplies its value. Event-only batches keep the same checkpoint.
There is no collection of past component bodies to maintain or discard.

The wire value has type `[checkpoint-ref]`, version zero, an empty declared type and a JSON
string with 64 lowercase hexadecimal digits. Ordinary checkpoint values require a positive
version. No tag inside an application's own JSON can request a lookup. The identifier is the
SHA-256 of the following two byte sequences in order, with no separator.

1. Go `json.Marshal` of the array `[contextId, name, extension, componentType, componentVersion,`
   `type, declaredType, version]`. The third element is a boolean. Named state uses false, the
   empty component type and component version zero.
2. The normalized EncodedValue's `Data` with typed Gent text replaced by its usual text IDs.
   This gives a reader without the application binding the same digest as a reader that can
   expand those IDs. Hashing uses a private dictionary and adds no unused text definitions to
   the batch. Opaque application JSON is unchanged.

The batch receipt covers this representation. A live batch remembers only which slots to
project. The encoder hashes their current values again when checking the receipt. A detached
batch keeps its original references. Old v5 documents with inline values keep their original
receipts. Check the receipt and cursor before resolving references so an old duplicate still
works after the component changes. Resolve each reference from the same slot of the preceding
checkpoint. Verify its digest and the combined component expansion bounds before accepting it.

The Recorder, RunView and RunState always see full checkpoint values. A standalone RunView or
RunStateSnapshot includes the current bodies. No lookup of a prior batch, application service
or attachment is needed. Update readers before enabling a new writer in a mixed deployment.
A reader from v0.25.0 cannot apply a reference batch. The compatibility guarantee runs from
older stored data to newer readers.

See the [100-checkpoint benchmark](checkpoint-components-20261226.md) for archive sizes,
standalone documents, save time, replay time and allocations with and without compression.

### Private data in queued tasks and standalone outcomes

The storage envelope remains v5. The component versions for `Task` and `SavedOutcome` are
independent of that envelope. Version 1 has the original fields. Keep its exact encoding for
unseeded tasks and outcomes in checkpoints so earlier receipt checks still work. Version 2
requires one complete `SavedCheckpointState` field, `InitialLoopData` or `LoopData`. A v1
reader must reject these components. Ignoring a new field could silently start a worker with
empty data. Upgrade all queue workers and outcome readers before enabling the new writer.

Only admission uses the queue copy. The first checkpoint accepts the component in the root
extension. Following checkpoints use the ordinary component reuse rule. PrepareSave uses the
expanded root extension once in the separate outcome document because that reader has no
prefix. No extra copy enters the admitted task, the embedded outcome or the previous result.
Opening an outcome does not run a factory. The destination supplies the restore method.

### Compaction and managed tool evidence

A keyed `ModelMessage` uses component version 2 for `ContextKey`. A program dispatcher
record with managed inner calls uses version 2 of `toolCallRecordData` for `ProgramCalls`.
Without those fields the writer uses the original version 1. Both versions can occur in
one document, in either order. Select field layouts by type and component version. A lookup
by type alone can use the shorter layout for a later value and lose accepted evidence.

The active history stores the source turn and application key with the admitted message.
A new summary links to its direct sources. It also carries the identities of covered work
still active beside it. A worker can use those identities after a RunStateSnapshot restore
without fetching earlier summaries or archived tool results. A historical summary without
this information cannot justify skipping any work. Keep its original receipt unchanged.

## Historical v3 and v4 measurements

### Four-file measurement

One mock-provider turn received a text prompt, three images, and a PDF in order. The four
original files totaled 3,555,362 bytes. Both writers used their default compression policy.

| Stored bytes | v0.10.1, storage v3 | Storage v4 |
| --- | ---: | ---: |
| Three complete batches | 23,756,832 | 23,115 |
| Optional terminal RunStateSnapshot | 9,499,323 | 7,493 |
| Separate file objects | 0 | 3,555,362 |

Counting the file objects once, the three batches and files used 3,578,477 bytes, 84.9% less
than the v3 batches. Each model request still carried all four original files. This measurement
counts stored bytes for this input. It excludes database indexes and provider transport overhead.

### Codec time and allocations

The existing three-turn document benchmark also measures encoding and decoding. The table gives
the median of three alternating runs of v0.10.1 and v4 on Go 1.24.10, an AMD Ryzen 7 5800HS,
with `GOMAXPROCS=2` and a 200 ms benchmark interval. Time is elapsed milliseconds per operation.
Allocated bytes include temporary values. These operations exclude attachment-store I/O.

| Input | Document | Operation | v3 ms | v4 ms | v3 allocated bytes | v4 allocated bytes |
| --- | --- | --- | ---: | ---: | ---: | ---: |
| Media | RunStateSnapshot | Encode | 6.39 | 1.83 | 1,546,927 | 309,006 |
| Media | RunStateSnapshot | Decode | 12.37 | 2.64 | 1,680,195 | 563,487 |
| Media | RunView | Encode | 13.64 | 6.56 | 2,836,644 | 1,355,764 |
| Media | RunView | Decode | 35.22 | 7.66 | 4,819,958 | 1,497,666 |
| Text | RunStateSnapshot | Encode | 1.55 | 1.68 | 303,702 | 336,721 |
| Text | RunStateSnapshot | Decode | 2.27 | 2.47 | 566,838 | 572,093 |
| Text | RunView | Encode | 6.00 | 6.48 | 1,316,106 | 1,405,901 |
| Text | RunView | Decode | 7.41 | 6.94 | 1,510,595 | 1,494,017 |

In the text case the complete RunStateSnapshot grew from 6,573 to 6,861 bytes. The RunView
grew from 10,969 to 11,301 bytes. The v4 dictionary and its IDs have a storage cost. Its
cross-batch saving applies when later batches can refer to text already present in the run.

### Display JSON and transfer size

On 2026-12-07, one text-only run completed 12 turns and produced 36 batches and 84 events. Each
turn received a short prompt and returned `done`. The initial prototype shared history records.
The released display also shares equal text, tool schemas, and other repeated JSON values.
Each row uses the same run. The gzip column measures the complete document at level 9.

| Representation of the same run | Bytes before HTTP compression | Bytes after gzip |
| --- | ---: | ---: |
| Ordinary display JSON | 91,958 | 6,835 |
| Display prototype sharing history records | 72,260 | 6,282 |
| Display version 1 | 45,992 | 6,587 |
| V4 archive with plain tables | 53,449 | 9,369 |
| V4 archive with default Snappy and base64 | 20,309 | 14,286 |

In the prototype, 135 distinct JSON keys occurred 2,086 times. Keys occupied 25,622 bytes,
including their quotes and colons. Repetitions after the first occurrence used 21,955 of those
bytes. Repeated string values used another 33,169 bytes, including quotes. Run and context IDs
were frequent. Gzip reduces network transfer. The browser still receives the full decompressed
document for parsing. Display v1 used 50.0% fewer bytes before gzip and 3.6% fewer bytes after
gzip than ordinary JSON. Its gzip body was 305 bytes larger than the history-only prototype.
At gzip level 6, ordinary JSON used 7,105 bytes and display v1 used 6,813 bytes.

#### Encoding cost and explorer memory

The final comparison used the v4 archive in the [v0.22.0 source][display-fixture]. Its 20,309
bytes have
SHA-256 `938d11275296aa44c1d3c1df3ff82496c8e161977099f69be5f18b168b8cae0b`. The ordinary
JSON matched the original sample byte for byte. The explorer resolved both inputs to the same
complete logical view, including history, events, identities, and receipts. Encoding display v1
also left the recovered archive's storage bytes intact.

| Median on the same run | Ordinary JSON | Display v1 |
| --- | ---: | ---: |
| Go encoding time | 0.369 ms | 2.621 ms |
| Go bytes allocated per encoding | 112,605 | 836,478 |
| Go allocations per encoding | 350 | 10,275 |
| Extra JavaScript heap with the explorer open | 1,108,872 B | 1,010,416 B |

The Go figures are medians of three benchmark runs on Go 1.24.10, Linux amd64, on an AMD Ryzen
7 5800HS with `GOMAXPROCS=4`. Each iteration encodes the same loaded view. Display v1 builds a
table to preserve repeated content. On this sample it took 7.1 times the encoding time and
allocated 7.4 times the bytes of ordinary JSON.

The browser figures are medians of seven opens per format in Chrome 158.0.8127.107. Each trial
used a new browser context. The test alternated the format order and collected garbage before
each heap reading. It measured the change from the loaded explorer module to the open explorer.
The median JavaScript heap increase fell by 98,456 bytes (8.9%). This measures retained JavaScript
heap. It excludes native browser memory and temporary allocations during parsing.

The original fixture is `internal/multiturntest/testdata/storage/v4-display-12.json` in v0.22.0.
The command below now compares both encoders on a new v5 run with 12 turns and 144 events.
Run it from the repository root.

```sh
GOMAXPROCS=4 go test ./internal/multiturntest -run '^$' \
  -bench '^BenchmarkRunViewDisplay$' -benchmem -count=3 -timeout 300s
```

[display-fixture]: https://github.com/rickchristie/gent/tree/v0.22.0

## Storage boundary

`CodecRegistry.Marshal` writes a versioned JSON document for SaveBatch, RunView, or a registered
value. `MarshalRunState` writes the same envelope around the compact state. Its payload includes
the run schema, and the document digest protects that schema and the state together.

**Permanent discriminator.** Every durable Gent format from v5 onward is a JSON object with
exactly one top-level `formatVersion`. Its value is a positive unsigned 64-bit decimal integer.
The writer emits it first. Readers accept any field order. They check the encoded size, JSON
syntax, and discriminator before applying the selected version's field or integrity rules.
All other fields belong to that version. A later version can replace the tables, compression,
digest, and payload encoding, including storing a binary payload as a JSON string.

A standalone registered value uses the same v5 envelope. Its data contains typed tables. A run
document also carries the text dictionary described above.

```json
{
  "formatVersion": 5,
  "data": {
    "types": ["/int"],
    "layouts": [
      [["type", {"type": 0}], ["version", {"constant": 1}], ["data"]]
    ],
    "shared": [],
    "root": [0, 95]
  },
  "digest": "SHA-256 in lowercase hexadecimal"
}
```

The example's digest is a label, not a valid digest. The real digest covers the fixed format marker
`gent-saved-document:5` followed by a newline, then the exact bytes of `data`. The outer object's
whitespace is not covered. Changing the spelling or whitespace inside `data` requires a new digest.
The format marker is checked before decoding. A digest provides integrity, not authentication.

In v5, an object in `data` holds the plain payload. A JSON string holds those tables in a Snappy
block encoded in canonical base64. The digest includes the quotes and the exact encoded
bytes. The JSON kind therefore determines the representation and is covered by integrity. Both
forms carry the same typed tables. Table references belong to the document. A batch can also
require earlier run text or checkpoint components from the preceding accepted state.

The default writer tries compression for table data of at least 8 KiB and keeps it only when the
quoted base64 result is at least one eighth smaller. Count base64 overhead in this decision.
Already compressed media must not grow in storage. Use
`WithCodecCompression(CodecCompressionNone)` for directly readable tables. Snappy was selected over
fast gzip because the business workload showed lower CPU cost. The extra gzip saving did not justify
its extra CPU for many active conversations. See the footprint report for measurements.

`types` stores concrete names, declared field types, and container type declarations once. The
registry still resolves names. The document cannot load code or create an unregistered named type.
Registration is checked when a value is used, so an unknown saved field can be ignored after a
compatible code change without requiring its removed type's codec.

Codec names must contain valid UTF-8. JSON replaces malformed bytes with U+FFFD, which can make a
registered type unreadable or select a different binding after storage. Both registration APIs
reject such names before changing either map. Valid Unicode names, including U+FFFD, remain valid;
do not normalize or replace bytes to repair an invalid registration.

Application registrations cannot use the decoder's value tags or type aliases: `bytes`, `nil`,
`pointer`, `slice`, `array`, `map`, `time`, `error`, `encoded-value`, `raw-json-bytes`,
`raw-json-nil`, `any`, `content`, and `error-interface`. They also cannot start with `*`, `[`,
or `map:`.
Reserve these full prefixes, including incomplete syntax, so a name cannot replace a derived type
description. Both registration APIs check this rule before changing either registry map. Checking
only for duplicate map entries is not sufficient: these reserved names have no ordinary bindings.
A rejected registration must leave existing values readable and allow a valid name for that type.

Each layout is an ordered list of field declarations:

- `["field"]` takes one value slot from the record.
- `["field", {"type": 0}]` takes the string at type-table index zero.
- `["field", {"constant": 1}]` takes a fixed scalar value.

The value grammar has no collision with original arrays or objects:

- `[layoutIndex, ...slots]` is a record. The slot count must match its layout.
- `[-1, ...items]` is an array.
- `[-2, sharedIndex]` is a reference to an earlier shared definition, or any definition at the root.
- `[-3, jsonValue]` is an opaque JSON leaf owned by a component codec.
- Strings, numbers, booleans, and null are literal scalars. Number tokens remain exact.

Custom JSON is opaque. Native `json.RawMessage` fields keep the existing exact byte representation;
they are not parsed and rewritten as provider instructions. Nil and empty containers, named types,
typed nil pointers, declared types, versions, and all content remain distinct.

## Construction and sharing

The encoder builds tables from the typed value tree before complete JSON serialization. Framework
codecs expose their typed children to that tree. Application codecs keep their JSON contract.
Each schema is prepared once per document. Struct fields and map entries retain deterministic order.
No global ID allocation is used. Bounded scratch indexes can be reused only after all application
references are cleared. A large encode must not set the retained scratch cost of later small events.

Map entries sort by the saved key type and data. Distinct pointer keys can have equal saved values,
including pointers inside struct, array, and interface keys. Tied entries sort by their complete
typed value bytes. All entries remain present, even when both saved key and value are equal. Pointer
addresses and Go map iteration cannot define storage order because neither survives decoding.
The value comparison only encodes tied groups. Ordinary distinct keys keep their existing receipts
and avoid this extra work. This rule applies before both component and storage encoding.

Zero-size pointer targets need nonzero backing storage when decoded or cloned. Go can otherwise
place separate empty targets at the same address and collapse map keys. Allocate a struct with the
target first and a trailing byte, then return the target's address. The pointer keeps its backing
storage alive. Check that same allocation on write and read. This adds no wire fields or address
identities and does not weaken duplicate-key validation.

Ordinary strings must contain valid UTF-8. Reject malformed bytes before encoding them, including
long cached strings, nested fields, and map keys. JSON replaces malformed bytes with U+FFFD; an
integrity digest computed after that conversion cannot detect lost content or combined keys.
An actual U+FFFD character is valid. Application codecs and explicit scalar JSON or text methods
retain their own format contract. Binary values can use byte slices. Clone uses the same value rule.
Compact framework wire structs must apply this rule too. Their direct JSON fields include saved
error messages and codes, stream source IDs, and component type names. These fields bypass the
ordinary scalar encoder and need validation before their compact representation is built.

Built-in time encoding keeps a JSON timestamp and offset, not location identity or monotonic data.
Reject maps that depend on these omitted distinctions to keep keys separate. Inspect times inside
comparable struct, array, and interface keys. Normalize those times in a local comparison value;
compare other fields with Go key equality, including equal positive and negative zero. Reuse a
normalized time for each saved timestamp so time parser allocation cannot decide map support.
A non-nil framework pointer keeps each decoded occurrence distinct, including zero-size targets.
Application codecs own their private format and are not decoded merely to validate a map write.
Include typed nil errors and timestamps in the same comparison value. A key can become equal only
after both conversions. Default typed nil errors become nil in an interface. Include unchanged nil
interfaces in the comparison too. An explicit codec can retain its typed nil pointer and takes
precedence. Non-nil default errors decode to independently owned SavedError pointers. These keep
entries distinct. Preserve the reader's duplicate-key check and reject collisions before returning
bytes.
For roots and interface destinations, encode a nil error with the same nil envelope used after
loading. Concrete pointer destinations retain their declared type and existing encoding. This keeps
receipts stable for supported maps with one typed nil error key.
Ordinary scalar keys avoid this normalization work. Clone uses the same map validation before it
returns a normalized value. Reject before checkpoint replacement or batch acceptance, so previously
accepted state remains readable and can Continue without a repeated task submission.

Default error encoding produces `*SavedError`, including for reflection-registered error types.
Carry each field, element, map key, and pointer target's declared type through encoding. Before
writing a non-nil error, check that the destination can receive `*SavedError`. Root components have
no declared destination. Error and any interfaces accept the default representation; a concrete
error destination can require an explicit application ValueCodec. Nil errors decode as the
destination's zero value, so readable nil pointers and empty containers remain supported.
This check belongs at the normalization step. It needs no second traversal, document decode, or
application Decode call during writing. Custom codecs keep precedence and their exact-type return
contract. Reject a mismatch before replacing custom state or accepting a batch. Clone uses the same
portable check if its normalized child cannot fit. The previous accepted task can then Continue
after restoration without resubmission. RegisterType alone cannot opt out of error normalization.

Clone can directly copy an immutable scalar only when JSON/text methods cannot change its portable
value or validation. Detect value-receiver marshal methods and pointer-receiver unmarshal methods.
The scalar writer passes a value to json.Marshal, so a pointer-only marshal method does not apply.
Use the portable path before invoking applicable methods. This preserves JSON precedence, complete
field diagnostics, and errors.Is with or without an encoded-byte limit that permits the value.
Explicit ValueCodec bindings keep precedence. Ordinary scalars keep direct copies. Frozen event
data from Accepted/Live delivery and accepted archive data must contain the same logical value.

Repeated built-in strings and binary buffers reuse their encoded leaves within that call. A bounded
string cache includes short IDs and empty fields as well as long text. This avoids repeated JSON
escaping or base64 conversion before the table builder compares equal typed values. Named scalar
methods and application codecs keep their own behavior. These buffers do not escape into decoded
state.

Reflection registrations keep immutable field and scalar-method descriptions. They contain no
application values. Derived type names and field declarations are cached only within one encoding
operation, after their normal checks. A later call can see newly registered application types.
Typed table arrays avoid a temporary slice of boxed values. Initial container and child-index
capacity is bounded before child validation. A large slice of invalid zero-size values must not
allocate storage for every child before the first error. Valid larger values grow during traversal.
Child indexes use bounded scratch storage; saved output never borrows it. Exact table sizing gives
storage one output allocation and
keeps event byte accounting equal to the uncompressed document. Scalar JSON leaves need no tree
index after JSON marshaling has validated them; objects and arrays retain full expansion checks.

Equal typed nodes share an internal identity after a hash lookup and an exact comparison. Hash
equality alone is not sufficient. Wire sharing is selected only for a positive byte saving after
reference and table-entry costs. A conservative lower bound can leave a small saving unused. When
a parent is shared, its children are counted once for later sharing decisions. This prevents double
counting a saving. Definitions are emitted after their children, which makes references backward
only and prevents reference cycles.

The decoder indexes the stored JSON and builds a bounded view over the tables. Existing typed
decoders visit this view directly. They create new Go values for each logical occurrence. Thus an
outcome saved in two fields can use one wire definition while the loaded maps, slices, pointers,
and custom-codec buffers remain independent. No complete expanded JSON buffer is needed. A custom
decoder receives its own leaf buffer under its existing ownership contract.
Repeated long strings can share their decoded immutable value within that read. The decoder cache
ends with the read. Returned values never borrow mutable bytes from the encoded document.
This fast path applies only to built-in strings. Named scalars must run their JSON or text decode
methods, including validation. Their wire representation need not equal their logical value.
StreamChunk source IDs omit nil only; an empty non-nil slice is encoded as an empty array in both
component envelopes and storage tables.

RunView checks its compact replay projection against the archive by saved logical values. Go map
equality uses pointer-key addresses, so independently decoded copies can differ under DeepEqual
while containing exactly the same saved entries. The check uses ordinary equality first, then
compares complete typed trees when needed. It does not share decoded maps or omit the consistency
check. Real changes to history, runtime, checkpoint, or retained evidence still fail validation.
Complete archive validation uses the same rule when it reconstructs history from recorded events.
The fallback avoids expanded JSON document buffers and preserves codec failures as errors. It must
not apply a component-byte limit to an otherwise valid compressed archive during comparison.

Component `Encode`/`Decode` still use EncodedValue. They are not a second storage-document mode.
Batch receipt computation uses the typed batch with its original content references and BatchId
cleared. Storage table IDs and sharing decisions within a document do not affect the receipt.
Receipt hashing still creates a complete canonical JSON buffer. This change removes that buffer
from storage encoding and decoding; it does not remove the separate receipt-hashing cost.

## Validation and limits

The reader rejects duplicate or missing document fields, invalid tags, duplicate layout fields,
wrong slot counts, invalid type indexes, and missing or forward shared references. It checks all
shared definitions before it runs a custom decoder. It then applies the existing typed and logical
state checks. RunState load retains Ready, Invalid, and Incompatible results. An unexpected custom
codec failure retains its wrapped error. Unmarshal does not change its target on failure.

The following bounds apply before typed construction:

- MaxEncodedBytes bounds the stored JSON, including the RunStateSnapshot envelope.
  It also applies to component envelopes and uncompressed pending event documents.
- MaxExpandedBytes counts the complete logical JSON, including every reference use. Its zero default
  is 256 MiB. It also bounds decompressed table bytes before allocation.
  It separately bounds derived array types and reflective value allocations on both read and write.
- MaxExpandedValues counts logical JSON values, including repeated references and unknown fields.
  Its zero default is 4,194,304.
- Expanded document depth cannot exceed 512. Logical value depth cannot exceed 100 child levels.
  Fields, elements, map keys, and pointer targets add one level. Go interfaces and named type
  envelopes add none: they describe the same value. Write, read, and Clone share this rule.
  Framework codecs receive the current depth and count their own children. Clone must not restart
  codec-backed children at depth zero. Application codecs still own their private format limits.
- Each element or key type description permits at most 100 nested derived types. Read and write
  check this depth from the type root, independent of the containing value's depth. Registered
  types use their stable codec names. Unsupported type depth must fail before checkpoint acceptance.
- MaxBinaryBytes keeps the existing per-buffer binary bound.

Positive expansion limits replace the defaults. Encoded and binary limits remain unset at zero.
The expansion accounting uses checked addition before allocation; a small reference graph cannot
request exponential Go values or bypass a limit through an ignored field. Custom codecs still own
their internal allocation limits. These bounds measure the representation, not exact Go heap use.
Derived type checks divide before multiplication. This prevents nested array dimensions or a
container element count from overflowing reflection's address-space checks. A nil container still
needs its element type checked: a short type name can describe a very large inline array.
Direct Clone copies use the same whole-value and container-count bounds before allocation. A small
slice element can still request an oversized backing array. Maps check aggregate keys and values
separately; this does not count map overhead or combine them into one heap allowance. If a direct
copy cannot fit, Clone uses portable validation to retain the complete containing-field diagnostic.
It must not allocate the rejected copy before taking that path. MaxEncodedBytes does not select
whether these allocation checks apply. Binary buffers retain their separate MaxBinaryBytes rule.
There is no separate array-length cap. Such a cap can reject a type within the allocation bound,
especially an array of bytes or zero-size elements, after the writer has accepted it. The shared
size and depth rules keep saved custom components readable with the same registry and limits.
Validate a named envelope's underlying kind before decoding it at the same value depth. It must
contain the corresponding pointer, slice, array, or map envelope. A named byte slice uses bytes.
Nested named envelopes are invalid; accepting them would permit recursion without a depth bound.
Retain the underlying envelope's version, content, and assignment checks.
The document bound includes enclosing SaveBatch fields and is separate from logical value depth.
A component at its logical limit can exceed the document bound when placed in a batch. Keep the
save failure and earlier accepted state in that case; do not raise or skip the document bound.

Check a compressed document's integrity, base64, and declared decompressed size before allocating
the table buffer. Then validate every table and logical reference expansion before typed decoding.
The writer keeps plain tables if compressing them would exceed this decompressed-table bound.

Pending-event and Subscriber byte allowances still count the uncompressed document. Compression
must not permit a larger live queue. Small event accounting computes this exact length without
constructing the output buffer or hashing it. It runs the same codec and expansion validation.

## Reading old runs after an upgrade

Under D149, releases within the v5 baseline must read the original documents and append new
batches to the recovered run without a storage migration. Keep the appropriate historical reader
and convert Gent-owned data in memory as necessary. Application code continues to use
`Unmarshal`, `UnmarshalRunState`, `Apply`, and `Restore`.

Storage version, run schema, and individual component versions are separate. V5 starts with run
schema 8. When changing a Gent-owned type or reducer, keep its historical field meanings, native
bytes, and valid defaults. Preserve the original receipt algorithm for each saved batch schema.
For example, adding a Go field with a zero default can still change the re-encoded batch digest.
An old receipt must still validate, recognize an exact retry, and link the old head to a new batch.
Verify the fixed compatibility corpus before releasing any of these changes.

The application supplies readers for its own custom payloads and the bindings needed to recover an
external operation. Storage v1 through v4 and the earlier unversioned wrappers predate the
baseline. D149 requires the RunState loader to report Incompatible for an unsupported format.
Damaged v5 data is Invalid. An application decoder failure retains its operation error.

## Requirements review and checks

The final verification report is recorded in
[RunStateSnapshot size review](run-state-codec-size.md). The review must check the current
[multi-turn requirements](../../req-multi-turn.md), including the recovery and archive invariants,
ownership, custom data, typed results, savepoint coverage, native content, and concurrent use.

Run the repeatable cost comparison with:

```sh
go test ./internal/core -run '^$' -bench '^BenchmarkSavedDocument$' -benchmem -count=3 -timeout 300s
```

It compares the former complete typed envelope and the new document on the same accepted
three-turn run. Cases include text, native JSON, media, and large application data. State and
archive are measured separately. Existing benchmarks measure capture, state validation, and replay;
the format benchmark must not be presented as total restoration latency.
