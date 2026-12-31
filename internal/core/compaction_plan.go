package gent

import (
	"fmt"
	"maps"
	"slices"
)

// CompactionPlan fixes the selected order. Only the owning Runner can accept it.
type CompactionPlan struct {
	session *CompactionSession
	update  HistoryUpdate
}

// Compose concatenates the exact selections supplied by the caller. The main system
// prefix remains separate. No hidden task, pinned record or correction is appended.
// Reject competing versions and duplicate sources. Silently choosing one can lose a
// correction. Comparing content instead could merge two distinct writes with equal replies.
// Keep each protected group once and keep requests with all of their replies.
func (s *CompactionSession) Compose(selections ...Messages) (*CompactionPlan, error) {
	groups, err := s.historyGroups(slices.Concat(selections...))
	if err != nil {
		return nil, err
	}
	decision := &CompactionRecord{InputIds: s.inputs}
	update := HistoryUpdate{ExpectedDraftRevision: s.revision,
		Compaction: decision, Reason: ContextCompact}
	active := map[EntryId]bool{}
	for _, g := range groups {
		active[g.entry.Id] = true
		update.Active = append(update.Active, g.entry.Id)
	}
	for _, g := range s.originals {
		if g.protected && !active[g.entry.Id] {
			return nil, fmt.Errorf("gent: missing protected message group %q", g.entry.Id)
		}
	}
	// Include draft inputs used by a summary, even when the final prompt omits them.
	// Walk backwards to include dependencies, then publish them before their consumers.
	needed := maps.Clone(active)
	for i := len(s.drafts) - 1; i >= 0; i-- {
		g := s.drafts[i]
		if !needed[g.entry.Id] {
			continue
		}
		for _, id := range g.entry.Replaces {
			needed[id] = true
		}
	}
	for _, g := range s.drafts {
		if !needed[g.entry.Id] {
			continue
		}
		entry := *g.entry
		if g.summary {
			decision.SummaryIds = append(decision.SummaryIds, entry.Id)
			// Keep only covered versions still active beside this summary. The archive
			// retains its immediate source links independently of this bounded set.
			var keep summaryCoverage
			for _, id := range g.coverage {
				if active[id] {
					keep = append(keep, id)
				}
			}
			if len(keep) > 0 {
				entry.Metadata = maps.Clone(entry.Metadata)
				entry.SetMetadata(coverageKey, keep)
			}
		}
		update.AppendedEntries = append(update.AppendedEntries, &entry)
	}
	decision.Active = update.Active
	return &CompactionPlan{session: s, update: update}, nil
}
