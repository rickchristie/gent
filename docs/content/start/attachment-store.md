Give the Runner an `AttachmentStore` when a task, model, or tool supplies file bytes. The caller
can pass an image or PDF directly to `NewTurn`. Gent saves the file before it accepts the reference.
Text and ordinary structured data need no file store.
[AttachmentStore API](/reference/api/gent/#attachmentstore).

## Create the store

Use a file-backed SQLite database. The application owns the open `*sql.DB` and its lifetime. Gent
assigns the file ID. Use the pair `(RunId, Id)` as the key. Treat `Id` as opaque. Each
`AttachmentRef` also gives you the file's `MIMEType` and `SizeBytes`.

{{example:attachment-table}}

## Save a file with Put

A successful `Put` must make the complete file available to `Open`. Gent can retry a write after
an interruption, including when the file was stored but the next batch was never accepted.

{{example:attachment-put}}

The extra byte detects a source longer than the declared size. A single SQLite statement also
handles concurrent retries. A failed write leaves the original file intact.

## Read a file with Open

Return a fresh reader for the requested file. Pass read errors to the caller. A missing row returns
`sql.ErrNoRows`.

{{example:attachment-open}}

This SQLite example buffers one file per operation. For larger files, the same two methods can
stream to and from an object store.

## Send a PDF

Use the `model` from [Hello World](/start/hello-world/) and an open database named `db`. At startup,
call `files, err := NewSQLiteFiles(ctx, db)` and check the error. Give that store to the Runner.

{{example:content-store}}

Create `execCtx` with this Runner. Submit the PDF bytes in their original position in the task.

{{example:attachment-pdf}}

Check `err` and `result.Status` before using `answer`. Gent reads the PDF when the model needs it.
For a new file, the store is required even when the Runner has no Recorder. If the store is missing
or the write fails, Gent returns an error before it admits the task or calls the model.

When you use a [Recorder](/storage/save-batches/), save each complete batch as usual. In storage
v4, the PDF appears as a reference in the `SaveBatch`, `RunStateSnapshot`, and `RunView`.

## Preview one saved file

`saved, err := execCtx.Task()` returns the original text and ordered file references. After checking
`err`, the PDF in this example is the `*gent.AttachmentRef` at `saved.Messages[0].Parts[1]`.
Inspecting the task, replaying saved batches, or opening the run inspector reads zero files.
Use `codecs.MarshalRunViewDisplay(view)` to send these references to the explorer.
[Inspect a saved run](/start/inspect-run/).

For a download request, first check the viewer's access to the run. Replay its accepted batches
into `view`. Use `view.HasAttachment(id)` before you open a file or sign a download link. A file
can exist in storage even if the batch that refers to it failed to save.

{{example:attachment-check}}

The check uses the run ID and file ID in typed references. It includes earlier messages after
compaction. A file ID in text or application data does not count. This SQLite store needs only
the two IDs to open the file. Use the authorized run ID from the view, even if the browser sends
a different one.

The check reads no files. A file can still be missing from storage. Handle that error when
`copyAttachment` opens the selected file and copies it to the writer `dst`.

{{example:attachment-preview}}

Keep the files while any retained run or archive refers to them, including after compaction.
Give a restored worker access to the same files after a Gent upgrade.
[Storage compatibility](/storage/codecs/#upgrade-gent-with-saved-runs).

## Try it locally

Run the example tests from the Gent checkout. They use a temporary database and a local model
fixture, so you can try the full turn without a provider key.

```bash
go -C docs test ./examples -run '^TestSQLiteAttachment' -count=1
```

If you already use SQLite, pass your existing `*sql.DB` to `NewSQLiteFiles`. To use the driver from
the example, run `go get github.com/ncruces/go-sqlite3@v0.32.0` and add these imports.

{{example:attachment-driver}}

Open the database with `sql.Open("sqlite3", "attachments.db")` and check the error. Close the
database when the application is done with the store.
