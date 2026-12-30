Use an `AttachmentStore` to upload a file before a run exists, queue a task without file bytes,
or pass an image or PDF directly to `NewTurn`. Use the same store on each worker that can run
or recover the task. Text and ordinary structured data need no file store.
[AttachmentStore API](/reference/api/gent/#attachmentstore).

## Create the store

Use a file-backed SQLite database. The application owns the open `*sql.DB` and its lifetime. Gent
assigns a fresh UUID to each upload. Use `ref.Id` as the only object key. Two uploads of the same
file get different keys. To reuse one file, pass its original `*gent.AttachmentRef` each time.
The descriptor also carries `SHA256` for integrity, `MIMEType` for display, and `SizeBytes` for
the file length.

{{example:attachment-table}}

## Save a file with Put

A successful `Put` must make the complete immutable file available to `Open`. Accept a retry
with the same ID and bytes. Reject different bytes for an existing ID.

{{example:attachment-put}}

The extra byte detects a source longer than the declared size. A single SQLite statement also
handles concurrent retries. A failed write leaves the original file intact.

## Read a file with Open

Return a fresh reader for the requested file. Pass read errors to the caller. A missing row returns
`sql.ErrNoRows`.

{{example:attachment-open}}

This SQLite example buffers one file per operation. For larger files, the same two methods can
stream to and from an object store.

## Upload once and reuse the file

Check the caller's access, file type and size. Supply a seekable source such as a multipart file.
Gent reads from offset zero to compute the length and SHA-256 digest. It rewinds the file for
`Put`. Keep the source stable during the call and close it afterwards.

{{example:attachment-upload}}

Save the returned reference with your ownership records. When another request supplies an ID,
authorize that use and load the trusted descriptor from those records. A UUID alone grants no
access. Never take a complete descriptor from an untrusted client. You can use one reference
in several tasks, even across different runs.

## Queue a task before execution

Call [`task.SetInitialLoopData`](/extend/loop-data/#queue-private-data-for-a-worker) first
if the new run needs private data. A task can carry both file references and private data.

For a background worker, pass a regular task to `PrepareTask`. It validates the complete task
before uploading files, then returns an independent task. Each inline file becomes a new upload.
Existing references and image URLs require no file access. The original task stays unchanged.

{{example:attachment-queue}}

Store these bytes in the queue. On the worker, load them with `codecs.Unmarshal(document, &task)`
into a `var task gent.Task`, then pass `&task` to `runner.Run` or `runner.NewTurn`. The Runner
checks unfamiliar references at admission. Gent verifies the size and digest each time it reads
a file for execution. A missing or corrupt file stops that operation before model dispatch.

If the database transaction fails, reuse the prepared document on retry. Repeating preparation
with the original inline bytes creates new uploads. A later upload, encoding, or database error
can leave unreferenced files. Your application owns cleanup and retention across all tasks and
archives. `gent.ValidateTask(task)` checks structure and descriptors without any file I/O.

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
v6, the PDF appears as a reference in the `SaveBatch`, `RunStateSnapshot`, and `RunView`.

## Index files during Save

To check a download without replaying the run, call `createAttachmentIndex(ctx, db)` once in
the database that stores your batches. Check the error before accepting writes. A file can
belong to several runs, so the key includes both IDs.

{{example:attachment-index}}

In [the recorder's Commit method](/storage/save-batches/#implement-the-recorder), check the
writer, receipt and previous cursor. Call `linkAttachments(ctx, tx, batch)` in the transaction
that saves the new batch. Roll back the entire transaction on error. A successful `Put` alone
does not establish that the run used a file.

{{example:attachment-link}}

[`batch.Attachments()`](/reference/api/gent/#savebatch-attachments) returns one descriptor per
file ID in this batch, or `nil` if there are none. For example, admission can link a PDF, a
later tool can add an image, and the next request can refer to both. The index still has two
rows. Keep both rows after compaction. If your database uses its own run ID, use the ID bound
to `batch.RunId` in this transaction.

On a download request, check the caller's access to the run and file. Use the same run ID
as the index writer. Call `hasRunFile(ctx, db, runId, fileId)` and proceed only if it returns
`true, nil`. This query reads no file bytes.

{{example:attachment-lookup}}

An index entry shows that the archive references a file. The archive can include internal
tool results and exact provider responses. Apply your access rules before opening the file
or issuing a download link. For runs with an incomplete index, use the archive check below.

## Preview one saved file

`saved, err := execCtx.Task()` returns the original text and ordered file references. After checking
`err`, the PDF in this example is the `*gent.AttachmentRef` at `saved.Messages[0].Parts[1]`.
Inspecting the task, replaying saved batches, or opening the run inspector reads zero files.
Use `codecs.MarshalRunViewDisplay(view)` to send these references to the explorer.
[Inspect a saved run](/start/inspect-run/).

If you already have a replayed `view` or have no index, check membership directly on the
accepted archive. The same run and file permissions apply.

{{example:attachment-check}}

The check finds typed file references, including earlier messages after compaction. A file ID
in text or application data does not count. Check permission for both the selected run and the
file. Keep the authorized run ID in the host application. The descriptor carries only file data.

The check reads no files. A file can still be missing from storage. Handle that error when
`copyAttachment` opens the selected file and copies it to the writer `dst`.

{{example:attachment-preview}}

Keep the files while any retained run or archive refers to them, including after compaction.
Give a restored worker access to the same store. Gent uses the UUID as the file key.
A change to the file location must preserve access through that key. See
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
