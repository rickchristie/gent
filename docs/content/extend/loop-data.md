Use BasicLoopData when no custom fields are needed. A custom LoopData must implement CheckpointState
and TurnResetter. Each approved checkpoint captures the complete logical state.

Use this example when a caller knows that ten files are complete and a worker must check
the next file. Only the request to check a file goes to the model. The worker can read
the counts from the task and return the updated counts in the stored outcome.

## Separate run and turn fields

{{example:loop-data}}

ResetTurn performs local assignment only. It must not call a model, tool, or external service.
External work before admission could repeat after a failed save. Restore and Continue do not reset
turn fields.

## Capture and restore every field

{{example:loop-data-save}}

Encoding the value produces stable saved data. Do not return pointers to application fields that can
change after capture. Embedding BasicLoopData does not serialize added fields for you.

## Keep unchanged data small in storage

Return the complete value from `SaveCheckpointState` each time. Gent calls it even when you
expect no change. Gent can see a change inside a map or slice only after you save its contents.
Use stable JSON for the same state. A new timestamp or a different field order changes the bytes.

For example, suppose a 10 KiB plan stays the same for three checkpoints, then changes at the
fourth. Gent saves the plan in batches one and four. Batches two and three each carry a reference
to the accepted plan. If one field changes, Gent saves the complete changed component.
Small values stay inline. You need no extra store, change flag, or custom replay code.

Your Recorder still sees the complete value. Use [PrepareSave](/storage/save-batches/) to store
the batch. Replay expands each reference before Restore receives the state. A RunStateSnapshot
contains the current plan and can start recovery without the earlier batches.

## Queue private data for a worker

Register the checkpoint factory in the submitting service and on every worker. Each factory
call must return a fresh instance with its own mutable fields. Gent calls the factory once
at registration to check its identity. In this example the data also needs the codec for
`Progress`, so the factory captures the registry.

{{example:queued-data-factory}}

If the factory needs no registry, pass `gent.LoopDataCodec(newMemory)` directly to
`gent.NewConfiguredCodecRegistry` alongside `react.Codecs()` and your tools. The factory
signature is `func() gent.LoopData`. Give each checkpoint type and version one factory.
Use the outer `CheckpointType` and `CheckpointVersion` for this identity. The value that
`SaveCheckpointState` returns can use a different codec name and version.

{{example:queued-data-submit}}

`SetInitialLoopData` copies the data immediately. A failed call leaves any previous value
intact. Use `codecs.Marshal` for the queue. Ordinary JSON omits private data. Pass your
[attachment store](/start/attachment-store/) to `PrepareTask` if the task has files.

On the worker, call `codecs.Unmarshal(document, &task)` and check the error. Then use
`runner.Recorded().Run(ctx, name, &task)` with the same registry in `Config.Codecs`.
Gent resets the fresh instance and loads all supplied fields before the first checkpoint.
It saves the data as a checkpoint component. `execCtx.Task()` returns the accepted messages
and instructions. Gent never adds the private data to the model input.

Only the first task can set initial data. To continue a run, load the accepted state and
call `Resume`. Gent selects the factory by the accepted checkpoint, restores the latest
values, and skips the initial data. A later `NewTurn` resets only the turn fields.

## Change private data in a tool

Register this example with `gent.DefineTool("mark_checked", markChecked).MustBuild()`.
Only enable it on workers that use this data type. In a real tool, change the counts
after the check succeeds.

{{example:queued-data-tool}}

The handler sees the same instance as `execCtx.Data()`. Finish changes before returning.
Run operations that change this data in sequence. See the
[tool execution rules](/agent/tools/#use-private-run-data).

To show the model the updated count at the next compaction, see
[Refresh context during compaction](/start/compaction/).

## Read the data saved with an answer

Pass `save.Outcome.Document` from [PrepareSave](/storage/save-batches/) to this reader.
The reader needs the codec for `Progress`. It supplies the destination directly.

{{example:queued-data-read}}

After one call to `mark_checked`, the result is `Progress{Files: 11, TurnFiles: 1}`.
The same operation works for a pause. You can still read the typed answer separately
on success. Each restore gets its own input buffer. Give the method a fresh destination.
Only use the result if the method returns nil.

## Start with worker defaults

For tasks without initial data, use `Config.NewLoopData` to choose the initial instance.
If omitted, Gent uses `BasicLoopData`. On restore, Gent first looks for a registered factory.
If none matches, the configured default must match the checkpoint type and version.

{{example:loop-data-factory}}

Give that `config` to the Runner for your custom `loop`:

{{example:loop-data-runner}}

## Use the data inside Next

After a local file check succeeds, update the context's instance:

{{example:loop-data-use}}

The factory is not the data instance. Read `execCtx.Data()` inside the loop. Add a Recorder to the
same Config to keep progress after process exit. See [Save batches](/storage/save-batches/).

Add fields compatibly when their defaults preserve the old meaning. Preserve names, types, units,
and saved enum values while runs depend on them. Reject incompatible state explicitly. Gent does not
supply automatic migration or silently restart an unknown saved step.
