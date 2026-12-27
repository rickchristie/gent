package gent

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
)

// Get returns the active version in this selection. Keys belong to application messages.
func (s *CompactionSession) Get(msgs Messages, key string) (*CompactionMessage, bool) {
	for _, m := range msgs {
		if key != "" && s.owns(m) && m.ContextKey() == key {
			return m, true
		}
	}
	return nil, false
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
	positions := make(map[EntryId]int)
	var groups []*messageGroup
	for i := 0; i < len(msgs); {
		m := msgs[i]
		if !s.owns(m) {
			return nil, fmt.Errorf("gent: foreign compaction message at position %d", i)
		}
		g := m.group
		if first, ok := positions[g.source]; ok {
			return nil, fmt.Errorf("gent: duplicate source %q at positions %d and %d", g.source, first, i)
		}
		positions[g.source] = i
		if m.index != 0 || len(msgs)-i < len(g.messages) ||
			!slices.Equal(msgs[i:i+len(g.messages)], g.messages) {
			return nil, fmt.Errorf("gent: incomplete or reordered message group at position %d", i)
		}
		for _, part := range g.messages {
			if part.Role() == ChatMessageTypeSystem {
				return nil, fmt.Errorf("gent: system message in conversation at position %d", i+part.index)
			}
		}
		groups = append(groups, g)
		i += len(g.messages)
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

// Replace edits one application message and preserves its original position and key.
func (s *CompactionSession) Replace(
	msgs Messages, target *CompactionMessage, parts ...ContentPart,
) (Messages, error) {
	i, err := s.locate(msgs, target)
	if err != nil {
		return nil, err
	}
	old := target.group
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
	if reflect.DeepEqual(parts, target.Parts()) {
		return result, nil
	}
	entry := &HistoryEntry{Origin: old.entry.Origin, Metadata: maps.Clone(old.entry.Metadata),
		Replaces: []EntryId{old.entry.Id},
		Messages: []*MessageContent{{Role: target.Role(), Parts: slices.Clone(parts)}}}
	next, err := s.draft(entry, old.position)
	if err != nil {
		return nil, err
	}
	next.source = old.source
	result[i] = next.messages[0]
	return result, nil
}

// InsertBefore adds application guidance that expires at the next compaction.
func (s *CompactionSession) InsertBefore(
	msgs Messages, target *CompactionMessage, parts ...ContentPart,
) (Messages, error) {
	return s.insert(msgs, target, false, parts)
}

// InsertAfter adds application guidance after a complete group.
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
	entry := &HistoryEntry{Origin: RecordSystemInjected,
		Messages: []*MessageContent{{Role: ChatMessageTypeHuman, Parts: slices.Clone(parts)}}}
	entry.SetMetadata(insertedKey, true)
	added, err := s.draft(entry, target.group.position)
	if err != nil {
		return nil, err
	}
	return slices.Concat(msgs[:i], added.messages, msgs[i:]), nil
}

// Remove accepts only complete optional groups. It never changes the archive.
func (s *CompactionSession) Remove(msgs Messages, targets ...*CompactionMessage) (Messages, error) {
	if _, err := s.groups(msgs); err != nil {
		return nil, err
	}
	drop := make(map[*CompactionMessage]bool, len(targets))
	for _, m := range targets {
		if !s.owns(m) || m.group.protected || drop[m] {
			return nil, errors.New("gent: foreign, protected or duplicate removal target")
		}
		drop[m] = true
	}
	result := make(Messages, 0, len(msgs))
	for _, m := range msgs {
		if drop[m] {
			delete(drop, m)
			continue
		}
		result = append(result, m)
	}
	if len(drop) > 0 {
		return nil, errors.New("gent: removal target is absent or stale")
	}
	if _, err := s.groups(result); err != nil {
		return nil, err
	}
	return result, nil
}
