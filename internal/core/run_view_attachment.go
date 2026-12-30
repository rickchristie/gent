package gent

import (
	"iter"
	"slices"
)

// Attachments returns one reference per file ID in this batch, or nil if it has none.
// It keeps the first occurrence in checkpoint instructions, appended history, event evidence
// and outcomes, in that order. Each call returns independent descriptors and opens no files.
//
// In Recorder.Save, store the run and file IDs together with the batch. A later batch can
// repeat an ID or omit it after compaction. Keep earlier links. At each accepted cursor the
// union of these IDs matches RunView.HasAttachment, including files in native evidence.
// The application must still check permission to access the run and the file.
func (batch *SaveBatch) Attachments() []*AttachmentRef {
	var refs []*AttachmentRef
	seen := make(map[string]bool)
	for ref := range archiveAttachments(batch.Checkpoint, batch.appendedEntries, batch.Events) {
		if seen[ref.Id] {
			continue
		}
		seen[ref.Id] = true
		// A recorder can keep its index values after Save. Never give it a writable
		// pointer into the frozen batch used for retries and accepted events.
		saved := *ref
		refs = append(refs, &saved)
	}
	return refs
}

// RunView.accept appends these same entries to the archive. A recorder needs only the
// changes in this batch, even when compaction removes an entry from active history.
func (batch *SaveBatch) appendedEntries(yield func(*HistoryEntry) bool) {
	for _, event := range batch.Events {
		change := recordedHistoryChange(event)
		if change == nil {
			continue
		}
		for _, entry := range change.AppendedEntries {
			if !yield(entry) {
				return
			}
		}
	}
}

// HasAttachment reports whether the accepted archive contains an AttachmentRef with the given
// file ID. It includes history removed from the active context by compaction. It ignores
// text, application metadata and opaque codec data.
//
// This read-only check opens no files. The application must authorize access to the run
// and the file. Possession of an ID alone grants no access.
func (view *RunView) HasAttachment(id string) bool {
	if id == "" {
		return false
	}
	for ref := range RunAttachments(view) {
		if ref.Id == id {
			return true
		}
	}
	return false
}

// RunAttachments visits each occurrence so genttest can collect files in a stable order
// while HasAttachment can stop at the first match without building an index.
func RunAttachments(view *RunView) iter.Seq[*AttachmentRef] {
	if view.RunId == "" {
		return slices.Values([]*AttachmentRef(nil))
	}
	return archiveAttachments(view.Checkpoint, slices.Values(view.History.Entries), view.Activity)
}

// Admission appends task messages to history. Visit history once, then inspect the
// remaining event evidence. No encoded task, application state or file needs decoding.
func archiveAttachments(checkpoint *Checkpoint, entries iter.Seq[*HistoryEntry],
	events []*RecordedEvent,
) iter.Seq[*AttachmentRef] {
	return func(yield func(*AttachmentRef) bool) {
		more := true
		visit := func(part ContentPart) {
			// One message can contain more parts after the caller stops iteration.
			ref, ok := part.(*AttachmentRef)
			if more && ok && ref.Id != "" {
				more = yield(ref)
			}
		}
		if checkpoint != nil {
			visitInstructions(checkpoint, visit)
		}
		for entry := range entries {
			if !more {
				return
			}
			visitHistoryEntry(entry, visit)
		}
		for _, event := range events {
			if !more {
				return
			}
			visitArchiveEventParts(event.Payload, visit)
		}
		if more && checkpoint != nil {
			visitOutcomeParts(checkpoint.Outcome, visit)
			if more && checkpoint.LastOutcome != checkpoint.Outcome {
				visitOutcomeParts(checkpoint.LastOutcome, visit)
			}
		}
	}
}

// Hooks, tools and intermediate results can supply files that never enter history. Keep
// archive-only evidence separate from the content retained for execution after a restore.
func visitArchiveEventParts(payload any, visit func(ContentPart)) {
	switch event := payload.(type) {
	case *BeforeExecutionEvent:
		// Previous instructions need not appear in a request, for example after a stop.
		if event.Task != nil {
			visitMessages(event.Task.Instructions, visit)
		}
	case *AfterIterationEvent:
		if result := event.Result; result != nil {
			visitResultParts(result.Result, result.Refusal, visit)
		}
	case *AfterExecutionEvent:
		visitResultParts(event.Output, event.Refusal, visit)
	case *AfterToolCallEvent:
		if record, ok := event.Output.(*ToolCallRecord); ok && record != nil {
			visitToolRecordParts(record, visit)
		}
	default:
		visitModelEventParts(payload, visit)
	}
}

// A tool's accepted execution or recovery evidence can differ from the prepared reply.
// Rejected returns and private diagnostics stay inside their encoded envelopes.
func visitToolRecordParts(record *ToolCallRecord, visit func(ContentPart)) {
	visitContent(record.Response().Parts(), visit)
	if execution := record.Execution(); execution != nil {
		visitContent(execution.Parts, visit)
	}
	if recovery := record.Recovery(); recovery != nil {
		visitContent(recovery.Parts, visit)
		if recovery.Execution != nil {
			visitContent(recovery.Execution.Parts, visit)
		}
	}
}
