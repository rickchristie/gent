package gent

import (
	"errors"
	"fmt"
	"html"
	"maps"
	"math"
	"slices"
)

// Only the managed loop can establish execution evidence. Check nested parts before
// preparing any files so a rejected task has no storage side effects.
func validateTaskMessage(message *ModelMessage) error {
	if message.Continuation != nil {
		return errors.New("gent: a task cannot supply provider continuation")
	}
	return validateParts(message.Parts, "task")
}

// Selection order can change. Keep the accepted position and the selected position separate.
type activeContext struct {
	entry    *HistoryEntry
	position int
}

func latestContexts(entries []*HistoryEntry) map[string]activeContext {
	latest := make(map[string]activeContext)
	for i, entry := range entries {
		key := taskOrigin(entry).Key
		if key == "" {
			continue
		}
		if old := latest[key].entry; old == nil || entry.Order > old.Order {
			latest[key] = activeContext{entry, i}
		}
	}
	return latest
}

const revisionState = "gent:context_revisions"

// A custom strategy can discard a key or edit more than one of its sources. Number
// only the entries that enter history, in acceptance order. One counter per key
// survives compaction and recovery without keeping the discarded text.
func (execCtx *ExecutionContext) numberContexts(entries []*HistoryEntry) (*EncodedValue, error) {
	var revisions map[string]int
	for _, entry := range entries {
		source := taskOrigin(entry)
		if source.Key == "" {
			continue
		}
		if revisions == nil {
			var err error
			revisions, err = execCtx.contextRevisions()
			if err != nil {
				return nil, err
			}
		}
		last := revisions[source.Key]
		if last < 0 || last == math.MaxInt {
			return nil, fmt.Errorf("gent: invalid revision %d for context %q", last, source.Key)
		}
		source.Revision = last + 1
		revisions[source.Key] = source.Revision
		// A proposal can share metadata with another draft or an accepted entry.
		entry.Metadata = maps.Clone(entry.Metadata)
		entry.SetMetadata(taskSourceKey, source)
	}
	if revisions == nil {
		return nil, nil
	}
	encoded, err := execCtx.Codecs().Encode(revisions)
	return &encoded, err
}

func (execCtx *ExecutionContext) contextRevisions() (map[string]int, error) {
	saved, found, err := execCtx.CheckpointState(revisionState)
	if err != nil {
		return nil, err
	}
	if !found {
		return make(map[string]int), nil
	}
	revisions, ok := saved.(map[string]int)
	if !ok || revisions == nil {
		return nil, errors.New("gent: invalid context revisions")
	}
	return revisions, nil
}

// Application messages have already passed the text-only check. Pointer and value
// representations of the same ordered text parts describe the same application state.
func sameApplicationText(a, b []ContentPart) bool {
	return slices.EqualFunc(a, b, func(x, y ContentPart) bool {
		return applicationText(x) == applicationText(y)
	})
}

func applicationText(part ContentPart) string {
	if text, ok := part.(TextContent); ok {
		return text.Text
	}
	return part.(*TextContent).Text
}

// Keep an unchanged prefix intact wherever task order permits it. A changed value
// appends a new version. Earlier messages can still explain earlier actions.
func (execCtx *ExecutionContext) appendTaskRecords(messages []*ModelMessage) error {
	var end int
	var latest map[string]activeContext
	if slices.ContainsFunc(messages, func(m *ModelMessage) bool { return m.ContextKey != "" }) {
		entries, err := execCtx.Scratchpad()
		if err != nil {
			return err
		}
		end = len(entries)
		latest = latestContexts(entries)
	}
	last := -1
	for _, message := range messages {
		key := message.ContextKey
		prior := latest[key]
		previous := prior.entry
		if previous != nil && sameApplicationText(previous.Messages[0].Parts, message.Parts) {
			if prior.position > last {
				last = prior.position
				continue
			}
			// Reuse the accepted ID even if task order requires moving the block.
			draft := execCtx.ContextDraft()
			active := slices.DeleteFunc(draft.Active, func(id EntryId) bool { return id == previous.Id })
			err := execCtx.UpdateHistory(HistoryUpdate{ExpectedDraftRevision: draft.Revision,
				Active: append(active, previous.Id), Reason: ContextReplace})
			if err != nil {
				return err
			}
			last = end
			continue
		}
		source := taskSource{TurnId: execCtx.TurnId(), Key: key}
		entry := &HistoryEntry{Origin: RecordOriginal, Messages: []*MessageContent{{
			Role: message.Role, Parts: message.Parts,
		}}}
		if key != "" {
			entry.Origin = RecordSystemInjected
			if previous != nil {
				entry.Replaces = []EntryId{previous.Id}
			}
		} else if message.Role == ChatMessageTypeHuman {
			entry.Origin = RecordUserInput
		}
		entry.SetMetadata(taskSourceKey, source)
		if err := execCtx.AppendRecord(entry, true); err != nil {
			return err
		}
		// An appended message comes after every original position.
		last = end
	}
	return nil
}

// RequestParts projects application data only at the main request boundary. The
// original parts remain available to renderers, summary calls and archive readers.
func RequestParts(entry *HistoryEntry, message *MessageContent) []ContentPart {
	source := taskOrigin(entry)
	if source.Key == "" {
		return message.Parts
	}
	const format = `Application data. For each key, use the highest revision as a complete replacement.
Earlier revisions only explain past actions.
<context key="%s" revision="%d">%s</context>`
	block := fmt.Sprintf(format, html.EscapeString(source.Key), source.Revision,
		html.EscapeString(ContentText(message.Parts)))
	return []ContentPart{TextPart(block)}
}
