package gent

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// History owns the identity of each source. A task remains inspectable after the working
// version changes.
const (
	taskSourceKey  RecordMetadataKey = "gent:task_source"
	coverageKey    RecordMetadataKey = "gent:summary_coverage"
	insertedKey    RecordMetadataKey = "gent:compaction_insertion"
	noticeKey      RecordMetadataKey = "gent:user_retention_notice"
	otherNoticeKey RecordMetadataKey = "gent:retention_notice"
)

type taskSource struct {
	TurnId, Key string
	Revision    int
}
type summaryCoverage []EntryId

func taskOrigin(entry *HistoryEntry) taskSource {
	source, _ := entry.Metadata[taskSourceKey].(taskSource)
	return source
}

func checkApplicationMessage(m *ModelMessage) error {
	if strings.TrimSpace(m.ContextKey) == "" || !utf8.ValidString(m.ContextKey) {
		return errors.New("gent: context key must be nonblank UTF-8")
	}
	if m.Role != ChatMessageTypeHuman || m.Continuation != nil {
		return errors.New("gent: context requires a human message without native items")
	}
	return checkApplicationText(m.Parts)
}

func checkApplicationText(parts []ContentPart) error {
	visible := false
	for _, part := range parts {
		var text string
		switch v := part.(type) {
		case TextContent:
			text = v.Text
		case *TextContent:
			if v == nil {
				return errors.New("gent: nil application text")
			}
			text = v.Text
		default:
			return fmt.Errorf("gent: application text required, got %T", part)
		}
		if !utf8.ValidString(text) {
			return errors.New("gent: application text is not valid UTF-8")
		}
		visible = visible || strings.TrimSpace(text) != ""
	}
	if !visible {
		return errors.New("gent: empty application text")
	}
	return nil
}

// CompactionSession owns one attempt. Each exported slice has independent slots. Content
// and private group identity stay shared so a selection never copies media or native items.
type CompactionSession struct {
	Info *CompactionInfo
	// Active includes the entire current conversation in order, without the system prefix.
	Active Messages
	// Task selects current task messages still active and the latest value of each active key.
	Task Messages
	// Users selects active user prompts from every turn. Use Remove(Users, Task...) for earlier turns.
	Users Messages
	// Work selects eligible assistant messages, steering and complete exchanges.
	Work Messages
	// ActiveSummaries excludes superseded summaries.
	ActiveSummaries Messages
	// Protected holds pinned work and required groups. Standard summarization sends
	// them to both models. Compose must keep them, even in a custom strategy.
	Protected Messages

	instructions []*ModelMessage
	execCtx      *ExecutionContext
	revision     int
	inputs       []EntryId
	originals    []*messageGroup
	drafts       []*messageGroup
	omitted      bool
	closed       bool
}

// Messages can be ranged, indexed and reordered. Keep complete groups together.
type Messages []*CompactionMessage

// CompactionMessage identifies one version of one message in this attempt.
type CompactionMessage struct {
	group   *messageGroup
	message *MessageContent
	index   int
}

// ReAct puts a request and all its replies into a single history entry.
// A strategy sees individual messages but cannot accidentally split that unit.
type messageGroup struct {
	session  *CompactionSession
	entry    *HistoryEntry
	messages Messages
	// A pointer identifies both saved sources and temporary instructions without allocating
	// history IDs for request messages. A replacement retains its original source.
	source *HistoryEntry
	// Only prepared groups carry request messages. They keep the ID of the source
	// entry. Instructions have no source in history and use an empty entry ID.
	request       []*ModelMessage
	position      int
	order         int
	task          bool
	protected     bool
	user          bool
	summary       bool
	trackCoverage bool
	coverage      summaryCoverage
}

func (m *CompactionMessage) Role() ChatMessageType { return m.message.Role }

// Parts are borrowed read-only. Files stay as references.
func (m *CompactionMessage) Parts() []ContentPart { return m.message.Parts }

func (m *CompactionMessage) ContextKey() string { return taskOrigin(m.group.entry).Key }

// IsSteering distinguishes injected guidance from user input and keyed application data.
func (m *CompactionMessage) IsSteering() bool {
	e := m.group.entry
	return e.Origin == RecordSystemInjected && m.ContextKey() == "" &&
		e.Metadata[noticeKey] == nil && e.Metadata[otherNoticeKey] == nil
}

// LoopData returns the current borrowed application state. Treat it as read-only.
func (s *CompactionSession) LoopData() LoopData { return s.execCtx.Data() }

// ProposeCompaction runs only the planning phase. The Runner owns the acceptance boundary.
func ProposeCompaction(
	execCtx *ExecutionContext, strategy CompactionStrategy,
) (*HistoryUpdate, error) {
	s, err := newCompactionSession(execCtx)
	if err != nil {
		return nil, err
	}
	defer func() { s.closed = true }()
	plan, err := strategy.Compact(execCtx.Context(), s)
	if err != nil {
		return nil, err
	}
	if plan == nil {
		return nil, errors.New("gent: compaction strategy returned no proposal")
	}
	if plan.session != s {
		return nil, errors.New("gent: compaction plan belongs to another session")
	}
	plan.update.Compaction.Strategy = fmt.Sprintf("%T", strategy)
	return &plan.update, nil
}

func newCompactionSession(execCtx *ExecutionContext) (*CompactionSession, error) {
	execCtx.run.mu.RLock()
	entries, err := execCtx.activeEntriesLocked()
	revision := execCtx.draftRevision
	instructions := execCtx.taskInstructions
	required, requiredErr := execCtx.requiredHistoryLocked()
	execCtx.run.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	if requiredErr != nil {
		return nil, requiredErr
	}
	current := execCtx.runtimeSnapshot()
	s := &CompactionSession{
		execCtx: execCtx, revision: revision, instructions: instructions,
		Info: &CompactionInfo{
			RunId: execCtx.RunId(), TurnId: execCtx.TurnId(), Iteration: current.Iteration,
			Stats: statValues{current.Counters, current.TurnCounterBaselines, current.Gauges},
		},
	}
	latest := latestContexts(entries)
	for i, entry := range entries {
		s.inputs = append(s.inputs, entry.Id)
		source := taskOrigin(entry)
		g := s.group(entry, i)
		s.originals = append(s.originals, g)
		s.Active = append(s.Active, g.messages...)
		// Classify by accepted source. When live user steering is supported, include accepted
		// corrections in Task in turn order. Standard summarization must keep them verbatim.
		// Preserve the original submission separately.
		// On the next turn they become earlier whole prompts. Queued input and framework
		// feedback must never acquire this protection by sharing a role or matching text.
		g.task = latest[source.Key].entry == entry ||
			source.Key == "" && source.TurnId != "" && source.TurnId == s.Info.TurnId
		if g.task {
			s.Task = append(s.Task, g.messages...)
		}
		score, _ := GetImportanceScore(entry)
		_, notice := entry.GetMetadata(noticeKey)
		s.omitted = s.omitted || notice
		user := entry.Origin == RecordUserInput
		pinned := !user && score >= ImportanceScorePinned
		switch {
		case pinned || slices.Contains(required, entry.Id):
			g.protected = true
			// A required correction can become ordinary work once the main model
			// consumes it. Track its delivery now so it need not be summarized again.
			// A permanent pin or user prompt never enters the work selection.
			g.trackCoverage = !pinned && !user
			s.Protected = append(s.Protected, g.messages...)
		case user:
			g.user = true
			s.Users = append(s.Users, g.messages...)
		case notice, entry.Metadata[otherNoticeKey] != nil, source.Key != "",
			entry.Metadata[insertedKey] != nil:
			// A notice is regenerated by Retain. A custom insertion lasts one pass.
		case entry.Kind == HistorySummary || entry.Origin == RecordCompactedSynthetic:
			g.summary = true
			g.coverage, _ = entry.Metadata[coverageKey].(summaryCoverage)
			s.ActiveSummaries = append(s.ActiveSummaries, g.messages...)
		default:
			g.trackCoverage = true
			s.Work = append(s.Work, g.messages...)
		}
	}
	return s, nil
}

func (s *CompactionSession) group(entry *HistoryEntry, position int) *messageGroup {
	g := &messageGroup{session: s, entry: entry, source: entry,
		position: position, order: entry.Order}
	for i, m := range entry.Messages {
		g.messages = append(g.messages, &CompactionMessage{group: g, message: m, index: i})
	}
	return g
}

func (s *CompactionSession) draft(entry *HistoryEntry, position int) (*messageGroup, error) {
	owned, err := s.execCtx.NewHistoryEntry(entry)
	if err != nil {
		return nil, err
	}
	g := s.group(owned, position)
	s.drafts = append(s.drafts, g)
	return g, nil
}
