package gent

import (
	"errors"
	"fmt"
	"maps"
	"slices"
)

// Get returns all occurrences of key in selection order. Each result owns its slots.
func (s *CompactionSession) Get(msgs Messages, key string) Messages {
	var matches Messages
	for _, m := range msgs {
		if key != "" && s.owns(m) && m.ContextKey() == key {
			matches = append(matches, m)
		}
	}
	return matches
}

// GetLatest selects the last accepted source for key in msgs. A local edit retains
// its source order, even when the caller moves it to another position.
func (s *CompactionSession) GetLatest(msgs Messages, key string) (*CompactionMessage, bool) {
	var latest *CompactionMessage
	for _, m := range msgs {
		if key != "" && s.owns(m) && m.ContextKey() == key &&
			(latest == nil || m.group.order > latest.group.order) {
			latest = m
		}
	}
	return latest, latest != nil
}

func (s *CompactionSession) owns(m *CompactionMessage) bool {
	return !s.closed && m != nil && m.group != nil && m.group.session == s &&
		m.group.messages[m.index] == m
}

// InOrder merges selections in source order. Equal positions keep the caller's order.
// Validation at Summarize and Compose rejects duplicate sources instead of losing evidence.
func (s *CompactionSession) InOrder(selections ...Messages) Messages {
	result := slices.Concat(selections...)
	slices.SortStableFunc(result, func(a, b *CompactionMessage) int {
		if !s.owns(a) || !s.owns(b) {
			return 0
		}
		return a.group.position - b.group.position
	})
	return result
}

// Split counts complete groups from the end. Each result owns its slice slots.
func (s *CompactionSession) Split(msgs Messages, n int) (Messages, Messages) {
	if n < 0 {
		panic("gent: negative compaction window")
	}
	i := len(msgs)
	for n > 0 && i > 0 {
		i--
		for i > 0 && s.owns(msgs[i]) && s.owns(msgs[i-1]) && msgs[i-1].group == msgs[i].group {
			i--
		}
		n--
	}
	return slices.Clone(msgs[:i]), slices.Clone(msgs[i:])
}

// groups checks the entire selection before a model call or edit. Check identity first so
// a repeated or competing version has a useful diagnostic even in a partial group.
func (s *CompactionSession) groups(msgs Messages) ([]*messageGroup, error) {
	if s.closed {
		return nil, errors.New("gent: compaction session has ended")
	}
	positions := make(map[*HistoryEntry]int)
	var groups []*messageGroup
	for i := 0; i < len(msgs); {
		m := msgs[i]
		if !s.owns(m) {
			return nil, fmt.Errorf("gent: foreign compaction message at position %d", i)
		}
		g := m.group
		if first, ok := positions[g.source]; ok {
			if g.source.Id == "" {
				return nil, fmt.Errorf("gent: duplicate instruction at positions %d and %d", first, i)
			}
			return nil, fmt.Errorf("gent: duplicate source %q at positions %d and %d",
				g.source.Id, first, i)
		}
		positions[g.source] = i
		if m.index != 0 || len(msgs)-i < len(g.messages) ||
			!slices.Equal(msgs[i:i+len(g.messages)], g.messages) {
			return nil, fmt.Errorf("gent: incomplete or reordered message group at position %d", i)
		}
		for _, part := range g.messages {
			if g.request == nil && part.Role() == ChatMessageTypeSystem {
				return nil, fmt.Errorf("gent: system message in conversation at position %d", i+part.index)
			}
		}
		groups = append(groups, g)
		i += len(g.messages)
	}
	return groups, nil
}

// Request messages have no place in the next conversation. Keep that boundary even
// when a prepared message represents actual history entered through SummaryMessages.
func (s *CompactionSession) historyGroups(msgs Messages) ([]*messageGroup, error) {
	groups, err := s.groups(msgs)
	if err != nil {
		return nil, err
	}
	for _, g := range groups {
		if g.request != nil {
			return nil, errors.New("gent: summary request message cannot enter history")
		}
	}
	return groups, nil
}

func (s *CompactionSession) locate(msgs Messages, target *CompactionMessage) (int, error) {
	if _, err := s.groups(msgs); err != nil {
		return 0, err
	}
	i := slices.Index(msgs, target)
	if i < 0 {
		return 0, errors.New("gent: target message is absent or stale")
	}
	return i, nil
}

// Replace edits application text or a request instruction. A change to a summary
// instruction stays in this request. Edit keyed history before calling SummaryMessages.
func (s *CompactionSession) Replace(
	msgs Messages, target *CompactionMessage, parts ...ContentPart,
) (Messages, error) {
	i, err := s.locate(msgs, target)
	if err != nil {
		return nil, err
	}
	old := target.group
	if old.request != nil {
		if old.entry.Id != "" {
			return nil, errors.New("gent: edit source history before preparing summary messages")
		}
		instruction := *old.request[0]
		instruction.Parts = slices.Clone(parts)
		if err := validateSummaryInstruction(&instruction); err != nil {
			return nil, err
		}
		replacement := s.Message(&instruction)
		replacement.group.position = old.position
		replacement.group.source = old.source
		result := slices.Clone(msgs)
		result[i] = replacement
		return result, nil
	}
	if old.protected || len(old.messages) != 1 ||
		target.ContextKey() == "" && old.entry.Metadata[insertedKey] == nil {
		return nil, errors.New("gent: only application text can be replaced")
	}
	if err := checkApplicationText(target.Parts()); err != nil {
		return nil, err
	}
	if err := checkApplicationText(parts); err != nil {
		return nil, err
	}
	result := slices.Clone(msgs)
	if sameApplicationText(parts, target.Parts()) {
		return result, nil
	}
	// Only an accepted change gets a revision. Editing a draft twice must not
	// publish its intermediate text. Reverting to the source needs no new entry.
	if target.ContextKey() != "" && old.entry != old.source {
		original := s.originals[old.position].messages[0]
		if sameApplicationText(parts, original.Parts()) {
			result[i] = original
			return result, nil
		}
	}
	entry := &HistoryEntry{Origin: old.entry.Origin, Metadata: maps.Clone(old.entry.Metadata),
		Replaces: []EntryId{old.source.Id},
		Messages: []*MessageContent{{Role: target.Role(), Parts: slices.Clone(parts)}}}
	next, err := s.draft(entry, old.position)
	if err != nil {
		return nil, err
	}
	next.source = old.source
	next.order = old.order
	next.task = old.task
	result[i] = next.messages[0]
	return result, nil
}

// InsertBefore adds guidance that expires at the next compaction. In a prepared
// summary request, it adds a user message only for that call.
func (s *CompactionSession) InsertBefore(
	msgs Messages, target *CompactionMessage, parts ...ContentPart,
) (Messages, error) {
	return s.insert(msgs, target, false, parts)
}

// InsertAfter adds guidance after a complete group. In a prepared summary request,
// it adds a user message only for that call.
func (s *CompactionSession) InsertAfter(
	msgs Messages, target *CompactionMessage, parts ...ContentPart,
) (Messages, error) {
	return s.insert(msgs, target, true, parts)
}

func (s *CompactionSession) insert(
	msgs Messages, target *CompactionMessage, after bool, parts []ContentPart,
) (Messages, error) {
	i, err := s.locate(msgs, target)
	if err != nil {
		return nil, err
	}
	if after && target.index != len(target.group.messages)-1 || !after && target.index != 0 {
		return nil, errors.New("gent: cannot insert inside a message group")
	}
	if len(parts) == 0 {
		return nil, errors.New("gent: insertion requires content")
	}
	if err := ValidateContentParts(parts); err != nil {
		return nil, err
	}
	if _, err := contentBytes(parts); err != nil {
		return nil, err
	}
	if after {
		i++
	}
	if target.group.request != nil {
		m := s.Message(&ModelMessage{Role: ChatMessageTypeHuman, Parts: slices.Clone(parts)})
		m.group.position = target.group.position
		return slices.Concat(msgs[:i], Messages{m}, msgs[i:]), nil
	}
	entry := &HistoryEntry{Origin: RecordSystemInjected,
		Messages: []*MessageContent{{Role: ChatMessageTypeHuman, Parts: slices.Clone(parts)}}}
	entry.SetMetadata(insertedKey, true)
	added, err := s.draft(entry, target.group.position)
	if err != nil {
		return nil, err
	}
	return slices.Concat(msgs[:i], added.messages, msgs[i:]), nil
}

// Remove returns the messages outside targets. Missing and repeated targets are harmless.
func (s *CompactionSession) Remove(msgs Messages, targets ...*CompactionMessage) (Messages, error) {
	return s.filter(msgs, targets, false)
}

// Intersect keeps matching messages in source order. Both filters check complete groups.
// Compose checks that all protected groups appear in the final selection.
func (s *CompactionSession) Intersect(
	msgs Messages, targets ...*CompactionMessage,
) (Messages, error) {
	return s.filter(msgs, targets, true)
}

func (s *CompactionSession) filter(msgs, targets Messages, keep bool) (Messages, error) {
	groups, err := s.groups(msgs)
	if err != nil {
		return nil, err
	}
	versions := make(map[*HistoryEntry]*messageGroup, len(groups))
	for _, g := range groups {
		versions[g.source] = g
	}
	selected := make(map[*CompactionMessage]bool, len(targets))
	for i, m := range targets {
		if !s.owns(m) {
			return nil, fmt.Errorf("gent: foreign compaction target at position %d", i)
		}
		g := m.group
		if v := versions[g.source]; v != nil && v != g {
			if g.source.Id == "" {
				return nil, errors.New("gent: conflicting versions of a summary instruction")
			}
			return nil, fmt.Errorf("gent: conflicting versions of source %q", g.source.Id)
		}
		versions[g.source] = g
		selected[m] = true
	}
	var result Messages
	for _, m := range msgs {
		if selected[m] == keep {
			result = append(result, m)
		}
	}
	if _, err := s.groups(result); err != nil {
		return nil, err
	}
	return result, nil
}
