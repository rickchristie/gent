# Run data explorer

Copy this directory into your web application. It uses browser modules and scoped CSS. No build
step, framework, server route, or chat state is required. Open `demo.html` through an HTTP server
to try a recovered JSON file by itself.

## Input

Replay accepted batches or load a saved RunView in Go. Call `codecs.MarshalRunViewDisplay(view)`
on the same registry. Send the returned JSON to the authorized operator. Use `json.Marshal(state)`
for a recovered RunState. File references need no store access until the operator opens a preview.

The explorer reads display version 1 and the earlier unversioned diagnostic layout. Version 1
stores shared values in an optional `displayValues` array. Each `{"$":i}` uses an earlier
definition in the array, or any definition from the root. A literal object whose only name is
`$` or `~` is wrapped as `{"~":object}`. The reader links shared objects in place. Logical field
paths, order, and source links stay intact. Copy and Download return the original input string.
An unknown display version produces an explicit error. Use Gent's storage codecs for recovery.

A saved message can contain only a provider continuation. Open its source to see the original
native items. A registered application error keeps its codec data and readable message, including
an error backed by a nil map. If that codec fails during inspection, the field shows its type,
path, and error. The other fields of the same record stay readable.
An application map key keeps its type and codec data in a list of key and value pairs.
Ordinary text keys remain JSON property names. An application's saved record fields include
zero values, nil collections, and empty collections even when its JSON tags omit them.

```html
<link rel="stylesheet" href="/explorer/style.css">
<div id="saved-run"></div>
```

```js
import {createRunExplorer} from '/explorer/index.js';

const explorer = createRunExplorer(document.querySelector('#saved-run'), {
  kind: 'view',
  json: displayJSON, // The exact string from MarshalRunViewDisplay.
  encoded: encodedJSON, // Optional exact CodecRegistry bytes, as a JSON string.
}, {
  fetchAttachment: (ref, signal) => api.getRunAttachment(runId, ref.id, signal),
});

// Replace the data at a later accepted savepoint. No worker is started.
explorer.update({kind: 'state', json: nextRecoveredJSON, encoded: nextEncodedJSON});

// Remove this instance when the application removes its host.
explorer.destroy();
```

For the chat server's existing `/api/inspect` response, pass `{kind: result.kind,
json: result.decoded, encoded: result.encoded}`. Each RunView or RunState instance owns its tabs,
raw JSON trees, byte sizes, Copy, and Download. The same component supports both kinds; the host
does not need separate raw-data panels or export handlers. Supply both strings from the same
accepted position. The component does not need the server's URL or a live ExecutionContext.

Supply `encoded` as an exact JSON string or an async function that returns the string. The
explorer calls that function on first opening **Encoded Saved State**. Bind it to the same run
and accepted position as the display. Omit it when only display JSON is available. Its tab then
states that no encoded data was supplied. The standalone page accepts a second file for encoded
bytes. Loading a new recovered file clears the previous encoded file to prevent a stale pair.

The optional `fetchAttachment(ref, signal)` callback returns a `Promise<Blob>`. Both inspectors
show the saved MIME type and size with zero file reads. Selecting **Open file** reads only the
selected file. Bind the callback to the authorized run ID. The host checks access to the run and
file and checks `view.HasAttachment(ref.id)` before serving it. Each upload has its own UUID.
The explorer verifies `sizeBytes` and `sha256` before display. Use HTTPS or localhost so the
browser can compute SHA-256. Reject the promise if the file is unavailable. Changing the selection
or closing the explorer aborts the read and releases its object URL. Omit the callback for a
metadata-only viewer.

The optional third argument also accepts `onSelect({kind, path, value})`. `path` is a JSON Pointer
into the diagnostic document. `value` is read-only data owned by this instance. Use the callback to
connect a separate source panel. Do not change the value. The built-in Source fields disclosure
already shows the selected record, including fields that have no special renderer.

## Exploration

- **Chronological** is the default view. Each point is a saved task, model call, or tool-call group.
  Select a point to read its input and output. Task points show the system messages first, then
  the original user messages. The system messages come from that task's first saved model request.
  Model points show new request content first. Repeated messages collapse in place; select
  **Full request** to read all effective messages in order. Call options, response choices,
  commentary, exposed reasoning, and tool requests remain available.
  Tools requested together share one point, whether execution was sequential or
  concurrent. Each tool has its own accordion for arguments, effective input, result, errors,
  recovery, and source events. More than one accordion can stay open for comparison.
- **Messages** shows instructions and saved messages. Switch to Active selection to read them in
  their saved selection order. Instructions stay outside compactable history. Saved origin
  distinguishes user input from generated guidance, even when both use the human role.
- **Tools** shows original arguments and execution results. Effective typed input after Hooks has
  its own disclosure. Source fields retain execution, recovery, and diagnostic evidence separately,
  with operation and attempt IDs. The next model request shows the exact prepared tool replies;
  the tool result view does not duplicate those replies or claim they have already been sent.
- **Activity** shows accepted events, with a payload view. RunState contains only retained recovery
  evidence. It cannot supply the earlier archive. RunView supplies the full accepted activity.
- **History** shows saved selection changes. RunView retains changes and original entries after
  compaction. RunState contains the selections needed for execution and recovery.
- **State** shows the saved position, turn, last completed answer, cumulative counters, turn
  counters, gauges, custom data, and continuation fields.
- **Encoded Saved State** shows the exact codec JSON, its UTF-8 byte size, Copy, and Download.
- **Recovered State JSON** shows the recovered value's JSON with the same controls. This JSON is
  for inspection. It is not a recovery format. Both tabs export the original supplied strings,
  including whitespace and large integer tokens. Parsing the display never changes the export.

Chronology uses EventSequenceNumber, not display timestamps. The execution-start event groups the
history records from one task admission, including supplied assistant and tool messages. Generated
guidance does not become a task merely because it uses a human role. A call's context, attempt, and
call ID join its start and finish. This keeps parallel calls separate. It also keeps recovery in a
later attempt separate from the unfinished original call. **No saved completion** means no finish
event is present. It does not claim that a worker is still running. A complete response
replaces its stream fragments in the display. If it is absent, saved fragments remain available.
Accepted output appears separately from the original candidate because output processing can
change it. Source disclosures keep the underlying events and their JSON paths.

**New content** compares the selected request with the previous available saved request in the
same execution context, including across turns and restored attempts. It compares complete message
values: role, ordered parts, tool IDs, metadata, and native continuation. Any changed message stays
visible in full. Identical occurrences match at most once, in order. A repeated user prompt added
to the conversation is still a new occurrence. Object field order does not affect the comparison.
When numeric precision or deep data prevents a reliable comparison, the message stays visible.
This conservative rule can show extra context; it must not hide an unverified match.

Repeated ranges keep their original message numbers and positions. Open an **Already sent** range
to read it without changing the view. **Full request** shows the complete message list, with paging
for long requests. The raw request and all call options remain under **Full request and call
options**. This is a display filter, not a change to the saved request or provider input. A missing
earlier request means that all messages are shown. RunState can compare only its retained requests.

Tool groups use the saved model response's native request IDs and names within their execution
scope. Accepted history can also link logical tool IDs to one request message, including IDs that
ReAct normalized. Nearby timestamps, matching tool names, or a reused ambiguous provider ID do not
prove a relationship. Calls without a saved link stay separate. Each attempt keeps its own group.

The task's system prompt is explicitly labeled as the **first saved effective request, after
Hooks**. RunView does not retain a separate instruction prefix on each task history entry. The
current checkpoint cannot prove an earlier prefix. If no request is present for that task, the
viewer states this limit. Each model point retains that call's own effective system messages.

RunState shows only its retained recovery evidence. Its chronology can be empty at a completed
savepoint. It does not contain the full activity archive. Use RunView for earlier tasks and calls,
and Messages for RunState's retained context. The component does not infer missing events from
history entry positions or enlarge RunState to create a full timeline.

Search covers the current section's text and identifiers. Lists show 12 records per page. Source
fields expand on demand and show large objects in groups of 50 fields. Model requests show 20
complete messages at a time, with a button to reveal more. New content also limits the number of
comparison ranges shown at once, so alternating new and repeated messages stay bounded.
No data is removed by paging. Wide
containers place the record list beside its details. Very wide containers also place a model
request beside its response. All model and user content is rendered as text, never HTML. Media
remain available in Source fields; the component does not fetch remote media or expose hidden
reasoning.

All disclosures use the same heading and body layout, including call details, repeated messages,
tool results, native data, errors, and nested JSON. Each body starts under its heading text. A
subtle guide line and consistent vertical gaps show the parent-child relation. Narrow containers
use a smaller indent so deeply nested data stays readable. Use the shared `disclosure` builder in
`dom.js` for new toggle views; separate spacing rules can make nested records look like siblings.
This shared layout also applies to the raw JSON, Activity, and State tabs. Source data still loads
on demand, and opening a node again reuses its existing body.

The explorer keeps the digits of unsafe integers and of decimals or exponents that would round
on display. Selection callbacks receive these tokens as strings. Source fields show a numeric
token without quotes and retain quotes on text with the same digits. Request comparison keeps
that distinction through shared references. Counter subtraction uses BigInt.
Pass the JSON **string**, not an object already parsed with `JSON.parse`, to avoid rounding an event
sequence before the component receives it. The original string remains the source for export.

Each instance owns its host contents. It registers no global event listeners and starts no network
requests. Copy reports clipboard failures inside the component. Downloads release their temporary
object URL after the browser starts reading it. An update preserves the current section and filter
for the same run and kind.
Invalid input throws and leaves the previous data visible. Parsing and indexes use memory in
proportion to the supplied document; paging bounds DOM work, not archive memory. Fetch large
archives on demand in the host application. RunState stays the compact execution view.

The CSS uses `--ge-ink`, `--ge-muted`, `--ge-line`, `--ge-accent`, and `--ge-paper` variables.
Override them on `.gent-run-explorer` to match the host application. Fonts use fallbacks when
Gent's example fonts are not present.
