package genttest

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"sort"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/executor"
	core "github.com/rickchristie/gent/internal/core"
	"github.com/rickchristie/gent/output"
)

// Scenario describes one task. The defaults use a text task, an OK answer and Gent's natural
// savepoints. A positive BatchCount adds real checkpoints before the outcome to reach that
// exact number. A count too small, or a limit that stops the run before the requested number,
// is a fixture setup error.
type Scenario struct {
	// Files optionally shares uploads with other runs. Record creates a store when omitted.
	Files      *MemoryAttachmentStore
	Task       *gent.Task
	Steps      Script
	BatchCount int
	Codecs     *gent.CodecRegistry
	Limits     []gent.Limit
}

// Row is the stored batch returned by a gent.BatchReader. Use row.Batch(t, codecs) to
// decode a fresh copy of the document without trusting the indexed receipt.
type Row = gent.StoredBatch

type archive struct {
	codecs     *gent.CodecRegistry
	id         string
	rows       []Row
	singleTask bool
}

// RecordedRun holds a real execution and its complete accepted prefix. Err records a scripted
// execution failure; the earlier rows remain available for recovery. Files is shared with the run.
type RecordedRun struct {
	RunPrefix
	RunId     string
	Files     *MemoryAttachmentStore
	Value     string
	Result    *gent.ExecutionResult
	Err       error
	submitted []byte
}

func (a *archive) Save(_ context.Context, batch *gent.SaveBatch,
	_ func() (*gent.RunState, error),
) error {
	data, err := a.codecs.Marshal(batch)
	if err != nil {
		return err
	}
	a.rows = append(a.rows, Row{Document: data, Receipt: batch.Receipt()})
	return nil
}

// Record runs the script with local services and saves every accepted batch. It builds views,
// snapshots and outcome documents on request. A supplied registry also handles application data.
func Record(t testing.TB, s Scenario) *RecordedRun {
	t.Helper()
	if s.BatchCount < 0 {
		t.Fatalf("genttest: negative batch count %d", s.BatchCount)
	}
	if s.Task == nil {
		s.Task = gent.NewTask(gent.TextPart("Test task."))
	}
	if s.Codecs == nil {
		s.Codecs = gent.NewCodecRegistry()
	}
	a := &archive{codecs: s.Codecs, singleTask: true}
	submitted, err := s.Codecs.Marshal(s.Task)
	check(t, err)
	files := s.Files
	if files == nil {
		files = NewAttachmentStore()
	}
	steps := freeze(s.Steps)
	if len(steps) == 0 {
		steps = Script{Answer{Text: "OK"}}
	}
	var pad func(*gent.ExecutionContext, Step) error
	if s.BatchCount > 0 {
		pad = func(execCtx *gent.ExecutionContext, step Step) error {
			remaining := 1
			switch step.(type) {
			case Answer, Refusal, Stop:
				// The Runner will save the terminal result or pause after this step.
			case Failure, ModelError:
				remaining = 0 // An unexpected error cannot create a terminal save.
			default:
				return nil
			}
			// Every extra row is a real, recoverable checkpoint at this iteration boundary.
			for len(a.rows)+remaining < s.BatchCount {
				if err := execCtx.CommitCheckpoint(gent.PhaseIterationReady); err != nil {
					return err
				}
			}
			return nil
		}
	}
	runner := fixtureRunner(steps, &gent.Config{
		Recorder: a, Codecs: a.codecs, Limits: s.Limits, AttachmentStore: files,
	}, pad)
	execCtx, err := runner.NewExecutionContext(t.Context(), "genttest")
	check(t, err)
	defer execCtx.Release()
	a.id = execCtx.RunId()
	value, result, err := runner.NewTurn(execCtx, s.Task)
	if s.BatchCount > 0 && len(a.rows) != s.BatchCount {
		t.Fatalf("genttest: requested %d batches, execution saved %d (error: %v)",
			s.BatchCount, len(a.rows), err)
	}
	run := &RecordedRun{RunId: a.id, Files: files, Value: value, Result: result, Err: err,
		submitted: submitted}
	run.RunPrefix = RunPrefix{BatchRange{a, 0, len(a.rows)}}
	return run
}

func check(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// SubmittedTaskJSON returns the original input encoded with the fixture's registry.
// It can contain inline files even when the accepted task refers to the attachment store.
func (r *RecordedRun) SubmittedTaskJSON(t testing.TB) []byte {
	t.Helper()
	return bytes.Clone(r.submitted)
}

// BatchRange selects ordered complete batches from one recorded run.
type BatchRange struct {
	a          *archive
	start, end int
}

// RunPrefix is the run through a complete accepted batch. Zero batches have no saved state.
type RunPrefix struct{ BatchRange }

// FromStoredBatches checks a complete prefix read from application storage. Supply rows in
// order from the first batch, with receipts from the database. A rejected or repeated row
// fails the test. An empty slice represents a run before its first save.
//
// The prefix owns its rows so the test can reuse or change the database buffers. Compare
// Cursor with the independently stored head to detect a missing tail.
func FromStoredBatches(
	t testing.TB, codecs *gent.CodecRegistry, runId string, rows []gent.StoredBatch,
) RunPrefix {
	t.Helper()
	a := &archive{codecs: codecs, id: runId, rows: cloneRows(rows)}
	prefix := RunPrefix{BatchRange{a, 0, len(rows)}}
	// Validate before exposing even Cursor or Rows. The compact state checks each receipt
	// without retaining the entire event archive.
	prefix.replay(t, gent.NewRunState(runId))
	return prefix
}

// Prefix selects the first n batches. Prefix(0) represents a database with no accepted rows.
func (r *RecordedRun) Prefix(n int) RunPrefix {
	r.checkCount(n)
	return RunPrefix{BatchRange{r.a, 0, n}}
}

// Suffix skips the first n batches. Suffix(n-1) redelivers the boundary batch when n is positive.
func (r *RecordedRun) Suffix(n int) BatchRange {
	r.checkCount(n)
	return BatchRange{r.a, n, len(r.a.rows)}
}

func (r *RecordedRun) checkCount(n int) {
	if n < 0 || n > len(r.a.rows) {
		panic(fmt.Sprintf("genttest: batch count %d outside 0..%d", n, len(r.a.rows)))
	}
}

// Through selects an exact accepted event cursor. A cursor inside a batch cannot be restored.
func (r *RecordedRun) Through(t testing.TB, cursor int) RunPrefix {
	t.Helper()
	if cursor == 0 {
		return r.Prefix(0)
	}
	rows := r.a.rows
	i := sort.Search(len(rows), func(i int) bool {
		return rows[i].Receipt.LastEventSequenceNumber >= cursor
	})
	if i == len(rows) || rows[i].Receipt.LastEventSequenceNumber != cursor {
		t.Fatalf("genttest: event %d is not an accepted batch boundary", cursor)
	}
	return r.Prefix(i + 1)
}

// Rows returns independently owned bytes so a test can change its database rows without
// changing later expectations or another reader.
func (r BatchRange) Rows() []Row {
	return cloneRows(r.a.rows[r.start:r.end])
}

func cloneRows(source []Row) []Row {
	rows := make([]Row, len(source))
	for i, row := range source {
		rows[i] = Row{Document: bytes.Clone(row.Document), Receipt: row.Receipt}
	}
	return rows
}

// Cursor is the last accepted event sequence number in the prefix, or zero before admission.
func (p RunPrefix) Cursor() int {
	if p.end == 0 {
		return 0
	}
	return p.a.rows[p.end-1].Receipt.LastEventSequenceNumber
}

type replayTarget interface {
	ApplyStoredBatch([]byte, *gent.BatchReceipt, *gent.CodecRegistry) (*gent.ApplyStateResult, error)
}

func (p RunPrefix) replay(t testing.TB, target replayTarget) {
	t.Helper()
	for i, row := range p.a.rows[:p.end] {
		result, err := target.ApplyStoredBatch(row.Document, &row.Receipt, p.a.codecs)
		if err != nil {
			t.Fatalf("genttest: replay run %q row %d batch %q: %v", p.a.id, i+1,
				row.Receipt.BatchId, err)
		}
		if result.Status == gent.ApplyApplied {
			continue
		}
		detail := string(result.Status)
		if result.Detail != "" {
			detail += ": " + result.Detail
		}
		t.Fatalf("genttest: replay run %q row %d batch %q: %s", p.a.id, i+1,
			row.Receipt.BatchId, detail)
	}
}

// RunView replays all accepted history into a new independent view, including an empty archive.
func (p RunPrefix) RunView(t testing.TB) *gent.RunView {
	t.Helper()
	view := gent.NewRunView(p.a.id)
	p.replay(t, view)
	return view
}

// Attachments returns one reference per accepted file ID, or nil if there are none.
// It keeps the first reference in instructions, history, activity and outcome order.
// Each call replays only this prefix and returns independent references without opening files.
func (p RunPrefix) Attachments(t testing.TB) []*gent.AttachmentRef {
	t.Helper()
	if p.end == 0 {
		return nil
	}
	var refs []*gent.AttachmentRef
	seen := make(map[string]bool)
	for ref := range core.RunAttachments(p.RunView(t)) {
		if !seen[ref.Id] {
			seen[ref.Id] = true
			refs = append(refs, ref)
		}
	}
	return refs
}

// RunState returns independent state suitable for Restore, or nil before the first save.
func (p RunPrefix) RunState(t testing.TB) *gent.RunState {
	t.Helper()
	if p.end == 0 {
		return nil
	}
	state := gent.NewRunState(p.a.id)
	p.replay(t, state)
	return state
}

// Replay resolves text from earlier batches and excludes later results from this prefix.
func (p RunPrefix) savedOutcome(t testing.TB) *gent.SavedOutcome {
	t.Helper()
	state := p.RunState(t)
	if state == nil {
		return nil
	}
	return state.CurrentTurnOutcome()
}

// Outcome returns the accepted pause or completion at this prefix, or nil before either
// occurs. Each call opens an independent result. Only a successful answer has a typed value.
func (p RunPrefix) Outcome(t testing.TB) *gent.Outcome {
	t.Helper()
	return core.BindOutcome(p.a.codecs, p.savedOutcome(t))
}

// StoredOutcome returns the standalone document and index fields that PrepareSave produces
// for this pause or completion, or nil before either occurs. Each call returns a new document
// so tests can edit a database row independently. An encoding error fails the test.
func (p RunPrefix) StoredOutcome(t testing.TB) *gent.StoredOutcome {
	t.Helper()
	saved := p.savedOutcome(t)
	if saved == nil {
		return nil
	}
	// Only tests that store the outcome need a second encoding of the accepted answer.
	stored, err := core.PrepareOutcome(p.a.codecs, saved)
	check(t, err)
	return stored
}

// RunStateSnapshotJSON returns a storage document for this cursor, or nil before admission.
// Requesting it does not insert a snapshot into the application's database.
func (p RunPrefix) RunStateSnapshotJSON(t testing.TB) []byte {
	t.Helper()
	state := p.RunState(t)
	if state == nil {
		return nil
	}
	data, err := p.a.codecs.MarshalRunState(state)
	check(t, err)
	return data
}

// RunViewDisplayJSON uses Gent's explorer encoder on the complete accepted prefix.
func (p RunPrefix) RunViewDisplayJSON(t testing.TB) []byte {
	t.Helper()
	data, err := p.a.codecs.MarshalRunViewDisplay(p.RunView(t))
	check(t, err)
	return data
}

// AcceptedTaskJSON returns the current turn's admitted task with ordered attachment references.
// No file is opened. A prefix before admission returns nil.
func (p RunPrefix) AcceptedTaskJSON(t testing.TB) []byte {
	t.Helper()
	if p.end == 0 {
		return nil
	}
	// Record admits one task. Only its first batch is needed at any later cursor.
	// Stored batches can span multiple turns, so use the latest accepted checkpoint.
	if p.a.singleTask {
		p.end = 1
	}
	checkpoint := p.RunView(t).Checkpoint
	if checkpoint == nil {
		return nil
	}
	task, err := p.a.codecs.Decode(checkpoint.Contexts[0].Task)
	check(t, err)
	data, err := p.a.codecs.Marshal(task)
	check(t, err)
	return data
}

// AcceptedEvents returns the selected saved envelopes with their real identities. Replay the
// preceding rows first so a detached tail resolves references to earlier text correctly.
func (r BatchRange) AcceptedEvents(t testing.TB) []*gent.RecordedEvent {
	t.Helper()
	if r.start == r.end {
		return nil
	}
	view := (RunPrefix{BatchRange{r.a, 0, r.end}}).RunView(t)
	first := r.a.rows[r.start].Receipt.FirstEventSequenceNumber
	i := sort.Search(len(view.Activity), func(i int) bool {
		return view.Activity[i].EventSequenceNumber >= first
	})
	// Release the preceding archive when the caller retains only the catch-up events.
	return slices.Clone(view.Activity[i:])
}

func fixtureId(i int) string { return fmt.Sprintf("fixture-%d", i) }

// Only archive fixtures supply a loop and local tool handlers. A Harness never makes these
// choices for an application. Each fixture response has a stable role for replay.
func fixtureRunner(steps Script, cfg *gent.Config, pad func(*gent.ExecutionContext, Step) error,
) *executor.Runner[string] {
	models := make(gent.ModelRegistry)
	for i, step := range steps {
		switch step.(type) {
		case Answer, Refusal, ToolCall, ModelError:
			models[fixtureId(i)] = newResponse(i, step)
		}
	}
	cfg.Runtime = gent.NewRuntime(models)
	cfg.ToolChain = steps.toolChain()
	loop := &scriptLoop{Agent: react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
		steps: steps, pad: pad}
	return executor.NewRunner(loop, cfg)
}
