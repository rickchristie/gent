Configure the loop and `gent.Config` before creating or restoring a context. Treat configuration and
reachable values as read-only while in use. Progress belongs to the execution context.

Set [`IncludeOutputInstructions`](/agent/tasks/#include-output-guidance) to append the output
processor's guidance on each new turn. A resumed turn keeps its accepted instructions.

## Select limits

{{example:config-limits}}

An empty Config does not disable recording bounds, subscriber bounds, or Go context cancellation.
Exact iteration limits use `>=` at completed iteration boundaries. Other limits use `>` on updates.

## Limit the complete conversation

{{example:config-run-limit}}

## Give the configuration to the Runner

Select one configuration before creating a context. This example uses `standard`; substitute
`unlimited`, `oneRule`, or `runLimit` to use another choice:

{{example:config-runner}}

Later examples also create or update a Config. Pass that value in place of `standard`. Complete
configuration before creating the Runner, then create a context and submit a task as shown in
[Hello World](/start/hello-world/).

LimitTurn is the default. LimitRun measures cumulative counters. Gauges always describe the current
turn. Continue does not reset an exhausted allowance. Restore with changed configuration if your
application chooses to permit more work.

## Read accounting

{{example:stats-read}}

`execCtx.Stats()` includes work that a save has yet to accept. For a fixed position, use
`batch.Runtime.Stats()` in [Recorder.Save](/storage/save-batches/#save-usage-with-the-batch),
`view.Runtime.Stats()` after archive replay, or `state.Stats()` before Runner.Restore.
All four implement `gent.StatsReader`. An empty replay target has zero usage.

## Usage by provider and model

Use any `gent.StatsReader`. This example reads the accepted usage from a replayed RunView.

{{example:model-usage}}

Both lists contain one `gent.ModelUsage` per recorded pair, sorted by `Provider` and `Model`.
Both return nil before the first recorded pair. `conversation` covers the full run. `reply`
starts at the latest `NewTurn` and includes work before a pause. Models used only on earlier
turns have zero counts in `reply`.

`UsageFor` reads the run totals for one pair. For a missing pair it returns the requested names
and zero counts. Check the list if you must distinguish a missing model from one with no
reported usage. You can change the returned rows without changing the statistics.

For a dashboard or a JSON column, use `gent.UsageByProvider(saved)` for the conversation or
`gent.TurnUsageByProvider(saved)` for the latest turn. Both maps use the same pairs and counts
as the lists. See [how to save and read usage](/storage/save-batches/#save-usage-with-the-batch).

Gent uses the provider and model on `AfterModelCallEvent`. A missing identifier stays empty.
The response can name a different model version. For example, if two providers each serve
`policy`, `gent.InputTokensFor("local", "policy")` selects the local one. The existing key
`gent.SCInputTokensFor + "policy"` still covers both. Use `gent.TotalTokensFor(provider, name)`
in a `LimitExactKey` rule to limit input plus output for one pair.

If `policy.InputTokens` is 51, `policy.CachedInputTokens` is 11 and `policy.OutputTokens` is 7,
the total is 58. The 51 input tokens already include the 11 cache reads.
`gent.SCCachedInputTokens` counts cache reads across the run. Zero can mean the provider did
not report cache usage. Your application applies prices and converts currencies. Keep response
metadata for other charges such as cache writes. Unsaved work can also incur charges.

Earlier saves retain their original counters. Provider breakdowns and cache counters start with
calls recorded by a writer that tracks them. A compact snapshot cannot recover missing details.

## Add a counter

{{example:stats-custom}}

Counters only increase. NewTurn establishes new turn baselines and resets gauges. Gent rebuilds
context-size gauges from retained state. Prefix rules apply to each matching key, not an implicit
sum of all matching keys.

## Common services

| Config field | Read next |
| --- | --- |
| ToolChain | [Tools](/agent/tools/) |
| Recorder, Recording | [Save batches](/storage/save-batches/) |
| AttachmentStore | [Implement an AttachmentStore](/start/attachment-store/) |
| Codecs | [Codecs](/storage/codecs/) |
| Subscribers | [Subscribers](/observe/subscribers/) |
| Hooks | [Hooks](/run/hooks/) |
| CompactionTrigger, CompactionStrategy | [Compaction](/run/compaction/) |
| NewLoopData | [LoopData](/extend/loop-data/) |

`SteeringMessages` replaces authored guidance where a field is set. Empty fields use defaults. These
strings are ordinary model input. Words such as FULL STOP are not execution commands.

## Set a counter prefix limit

On a Config before use:

{{example:config-prefix-limit}}

## Change default guidance

{{example:config-guidance}}
