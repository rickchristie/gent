package gent

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

const defaultUserMarker = "[Earlier user content was omitted during compaction.]"

// RetentionPolicy limits complete messages in one selection. A zero MaxBytes uses
// 32 KiB. A blank Marker defaults to the standard notice. Its bytes use the same budget.
type RetentionPolicy struct {
	MaxBytes int
	Marker   string
	Strategy RetentionStrategy
}

// RetentionStrategy may only select complete messages in source order. The session owns
// byte accounting and omission notices, including when the strategy returns no messages.
type RetentionStrategy interface {
	Retain(input *RetentionInput) (Messages, error)
}

// RetentionInput identifies the available messages and effective byte budget.
type RetentionInput struct {
	Messages              Messages
	MaxBytes              int
	Marker                string
	EarlierContentOmitted bool
}

// Retain keeps the newest contiguous suffix of complete groups that fits. Selection and
// notice are independent messages. Never turn a prohibition into a positive instruction.
func (s *CompactionSession) Retain(msgs Messages, policy *RetentionPolicy) (Messages, error) {
	groups, err := s.groups(msgs)
	if err != nil {
		return nil, err
	}
	in := &RetentionInput{Messages: slices.Clone(msgs), MaxBytes: 32 * 1024, Marker: defaultUserMarker}
	if policy != nil {
		if policy.MaxBytes != 0 {
			in.MaxBytes = policy.MaxBytes
		}
		if policy.Marker != "" {
			in.Marker = policy.Marker
		}
	}
	if in.MaxBytes < len(in.Marker) || strings.TrimSpace(in.Marker) == "" ||
		!utf8.ValidString(in.Marker) {
		return nil, fmt.Errorf("gent: retention allowance %d must fit a valid %d-byte notice",
			in.MaxBytes, len(in.Marker))
	}
	users := len(groups) == 0
	sizes := make(map[*messageGroup]int, len(groups))
	remaining := in.MaxBytes
	for _, g := range groups {
		users = users || g.user
		if g.entry.Metadata[noticeKey] != nil || g.entry.Metadata[otherNoticeKey] != nil {
			in.EarlierContentOmitted = true
			continue
		}
		for _, m := range g.messages {
			size, err := contentBytes(m.Parts())
			if err != nil {
				return nil, err
			}
			if size > in.MaxBytes-sizes[g] {
				sizes[g] = -1
				break
			}
			sizes[g] += size
		}
		if sizes[g] < 0 || sizes[g] > remaining {
			remaining = -1
		} else {
			remaining -= sizes[g]
		}
	}
	in.EarlierContentOmitted = in.EarlierContentOmitted || users && s.omitted
	if policy != nil && policy.Strategy != nil {
		copy := *in
		retained, err := policy.Strategy.Retain(&copy)
		if err != nil {
			return nil, fmt.Errorf("gent: retention strategy: %w", err)
		}
		return s.checkRetention(in, groups, sizes, retained)
	}
	if remaining >= 0 && !in.EarlierContentOmitted {
		return slices.Clone(msgs), nil
	}
	remaining = in.MaxBytes - len(in.Marker)
	start := len(msgs)
	for i := len(groups) - 1; i >= 0; i-- {
		g := groups[i]
		size, ok := sizes[g]
		if !ok || size < 0 || size > remaining {
			break
		}
		remaining -= size
		start -= len(g.messages)
	}
	return s.checkRetention(in, groups, sizes, msgs[start:])
}

func (s *CompactionSession) checkRetention(in *RetentionInput, source []*messageGroup,
	sizes map[*messageGroup]int, retained Messages,
) (Messages, error) {
	kept, err := s.groups(retained)
	if err != nil {
		return nil, err
	}
	omitted := in.EarlierContentOmitted || len(kept) != len(source)
	available := in.MaxBytes
	if omitted {
		available -= len(in.Marker)
	}
	index := 0
	for _, g := range source {
		if index == len(kept) || kept[index] != g {
			if g.protected {
				return nil, errors.New("gent: retention dropped protected context")
			}
			continue
		}
		size, ok := sizes[g]
		if !ok || size < 0 || size > available {
			return nil, errors.New("gent: retention exceeded its allowance or selected a notice")
		}
		available -= size
		index++
	}
	if index != len(kept) {
		return nil, errors.New("gent: retention changed source identity or order")
	}
	if !omitted {
		return slices.Clone(retained), nil
	}
	// A notice inserted into the summary request must stay out of saved history.
	if len(source) > 0 && source[0].request != nil {
		notice := s.Message(TextParts(ChatMessageTypeHuman, in.Marker))
		i := 0
		for i < len(retained) && retained[i].Role() == ChatMessageTypeSystem {
			i++
		}
		if i < len(retained) {
			notice.group.position = retained[i].group.position
		}
		return slices.Concat(retained[:i], Messages{notice}, retained[i:]), nil
	}
	notice := &HistoryEntry{Origin: RecordSystemInjected, Messages: []*MessageContent{{
		Role: ChatMessageTypeHuman, Parts: []ContentPart{TextPart(in.Marker)},
	}}}
	key := otherNoticeKey
	for _, g := range source {
		if g.user || g.entry.Metadata[noticeKey] != nil {
			key = noticeKey
			break
		}
	}
	if len(source) == 0 && s.omitted {
		key = noticeKey
	}
	notice.SetMetadata(key, in.Marker)
	position := 0
	if len(kept) != 0 {
		position = kept[0].position
	}
	g, err := s.draft(notice, position)
	if err != nil {
		return nil, err
	}
	return slices.Concat(g.messages, retained), nil
}
