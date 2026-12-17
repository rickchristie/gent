package gent

import "iter"

// HasAttachment reports whether the accepted archive contains an AttachmentRef with this
// view's RunId and the given file ID. It includes history removed from the active context
// by compaction. It ignores text, application metadata and opaque codec data.
//
// This read-only check opens no files. The application must authorize access to the run
// and handle missing files when it opens the object identified by (view.RunId, id).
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
	return func(yield func(*AttachmentRef) bool) {
		if view.RunId == "" {
			return
		}
		more := true
		visit := func(part ContentPart) {
			// One message can contain more parts after the caller stops iteration.
			ref, ok := part.(*AttachmentRef)
			if more && ok && ref.RunId == view.RunId && ref.Id != "" {
				more = yield(ref)
			}
		}
		checkpoint := view.Checkpoint
		if checkpoint != nil {
			visitInstructions(checkpoint, visit)
		}
		// Admission appends task messages to history. Its entries also cover every HistoryChange
		// in Activity, so we need neither the encoded task nor a second pass over those changes.
		for _, entry := range view.History.Entries {
			if !more {
				return
			}
			visitHistoryEntry(entry, visit)
		}
		for _, event := range view.Activity {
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
