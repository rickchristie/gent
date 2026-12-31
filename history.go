package gent

import (
	core "github.com/rickchristie/gent/internal/core"
)

// EntryId identifies an accepted history record across compaction and recovery. Equal content
// can describe separate tool attempts or repeated user instructions. Keep both identities.
type EntryId = core.EntryId

// HistoryRevision orders changes to history. A reorder can advance it without adding an entry.
// It is independent of the iteration count and the event sequence.
type HistoryRevision = core.HistoryRevision

type HistoryEntryKind = core.HistoryEntryKind

type ContextChangeKind = core.ContextChangeKind

// HistoryMessages stores an immutable group of conversation messages.
const HistoryMessages HistoryEntryKind = core.HistoryMessages

// HistorySummary stores a summary derived from earlier active context.
const HistorySummary HistoryEntryKind = core.HistorySummary

// HistoryCompaction stores the inputs and selection of an accepted compaction.
const HistoryCompaction HistoryEntryKind = core.HistoryCompaction

// ContextAppend adds records to the active context.
const ContextAppend ContextChangeKind = core.ContextAppend

// ContextReplace replaces the selected context with the proposed ordered entries.
const ContextReplace ContextChangeKind = core.ContextReplace

// ContextReorder changes active entry order without editing saved originals.
const ContextReorder ContextChangeKind = core.ContextReorder

// ContextExpire removes expired entries from the active context.
const ContextExpire ContextChangeKind = core.ContextExpire

// ContextCompact accepts a summary and a compacted context selection.
const ContextCompact ContextChangeKind = core.ContextCompact

// ContextCustom records a custom state or selection transition.
const ContextCustom ContextChangeKind = core.ContextCustom

// CompactionRecord links the inputs of a compaction to its summaries and next selection.
// Follow these identities in RunView to check where a fact disappeared across several passes.
type CompactionRecord = core.CompactionRecord

// ContextSelection gives the complete ordered list of active entries after a change.
// An omitted entry stays in the archive and can still explain a past model request.
type ContextSelection = core.ContextSelection

// StateValue replaces one named application value. It is structured data, not a text diff.
type StateValue = core.StateValue

// HistoryChange records one revision. Replay the structured changes in order. Comparing
// rendered text alone would miss a change of source, selection or private state.
type HistoryChange = core.HistoryChange

// HistoryUpdate proposes one context change. Compaction supplies its provenance here;
// the executor fills the decision identity and commits it with the trigger and checkpoint.
type HistoryUpdate = core.HistoryUpdate

// ContextDraft is the current proposed selection. Use its revision in HistoryUpdate to avoid
// overwriting a change made since the selection was read.
type ContextDraft = core.ContextDraft

// HistorySnapshot includes every entry and selection transition; compaction never removes evidence.
type HistorySnapshot = core.HistorySnapshot
