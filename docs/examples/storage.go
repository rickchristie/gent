package examples

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"sort"
	"sync"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/executor"
)

// Commit is an application storage operation. It accepts bytes, position, and receipt atomically.
type ByteStore interface {
	Commit(ctx context.Context, batch *gent.SaveBatch, save *gent.PreparedSave) error
}

// docs:start recorder-save
type BatchRecorder struct {
	Codecs *gent.CodecRegistry
	Store  ByteStore
	Every  int // Optional event interval for runs with infrequent compaction.
}

func (recorder *BatchRecorder) Save(ctx context.Context, batch *gent.SaveBatch,
	capture func() (*gent.RunState, error),
) error {
	save, err := recorder.Codecs.PrepareSave(batch, capture, recorder.Every)
	if err != nil {
		return err
	}
	// Commit stores the complete batch with any outcome and RunStateSnapshot.
	// The store checks the writer, previous position, and exact retry receipt before acceptance.
	return recorder.Store.Commit(ctx, batch, save)
}

// docs:end recorder-save

// MemoryStore is for tests and local examples. It does not survive a process exit.
// One process holds the writer; a distributed database must also check a writer lease.
type MemoryStore struct {
	mu   sync.Mutex
	runs map[string]*StoredRun
}

type StoredRun struct {
	Batches  []gent.StoredBatch
	Snapshot *gent.StoredSnapshot
	Head     int
	Receipts map[string][]byte

	Outcome            *gent.StoredOutcome
	OutcomeEventNumber int
}

func NewMemoryStore() *MemoryStore { return &MemoryStore{runs: map[string]*StoredRun{}} }

func (store *MemoryStore) Commit(ctx context.Context, batch *gent.SaveBatch,
	save *gent.PreparedSave,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	run := store.runs[batch.RunId]
	if run == nil {
		run = &StoredRun{Receipts: map[string][]byte{}}
		store.runs[batch.RunId] = run
	}
	row := save.Batch
	if previous, found := run.Receipts[row.Receipt.BatchId]; found {
		if !bytes.Equal(previous, row.Document) {
			return fmt.Errorf("receipt %s has different bytes", row.Receipt.BatchId)
		}
		return nil
	}
	if run.Head != batch.PreviousEventSequenceNumber {
		return fmt.Errorf("stored head %d does not match %d", run.Head,
			batch.PreviousEventSequenceNumber)
	}
	run.Batches = append(run.Batches, row)
	run.Receipts[row.Receipt.BatchId] = row.Document
	run.Head = row.Receipt.LastEventSequenceNumber
	if save.Snapshot != nil {
		run.Snapshot = save.Snapshot
	}
	// docs:start recorder-outcome
	if save.Outcome != nil {
		run.Outcome = save.Outcome
		run.OutcomeEventNumber = run.Head
	}
	// docs:end recorder-outcome
	return nil
}

// Read returns a stable container. Stored byte buffers are read-only.
func (store *MemoryStore) Read(runId string) StoredRun {
	store.mu.Lock()
	defer store.mu.Unlock()
	run := store.runs[runId]
	return StoredRun{Batches: append([]gent.StoredBatch(nil), run.Batches...),
		Snapshot: run.Snapshot, Head: run.Head,
		Outcome: run.Outcome, OutcomeEventNumber: run.OutcomeEventNumber}
}

// read implements the same range query as the SQL example on a stable in-memory index.
func (saved StoredRun) read(
	ctx context.Context, first, last, limit int,
) ([]gent.StoredBatch, error) {
	rows := saved.Batches
	start := sort.Search(len(rows), func(i int) bool {
		return rows[i].Receipt.FirstEventSequenceNumber >= first
	})
	end := start
	for end < len(rows) && end-start < limit && rows[end].Receipt.FirstEventSequenceNumber <= last {
		end++
	}
	return rows[start:end], ctx.Err()
}

func replayBatches(ctx context.Context, runId string, saved StoredRun, codecs *gent.CodecRegistry) (
	*gent.RunState, error,
) {
	// docs:start restore-batches
	state := gent.NewRunState(runId)
	err := state.Replay(ctx, codecs, saved.read, gent.ReplayOptions{
		LastEventNumber: saved.Head,
	})
	if err != nil {
		return nil, err
	}
	// docs:end restore-batches
	return state, nil
}

func loadRunState(ctx context.Context, runId string, saved StoredRun, codecs *gent.CodecRegistry) (
	*gent.RunState, error,
) {
	// docs:start restore-state
	state, err := gent.LoadRunState(ctx, codecs, saved.read, gent.LoadRunOptions{
		RunId:           runId,
		LastEventNumber: saved.Head,
		Snapshot:        saved.Snapshot,
		PageSize:        16,
	})
	if err != nil {
		return nil, err
	}
	// docs:end restore-state
	return state, nil
}

func restoreContext(ctx context.Context, runner *executor.Runner[string], state *gent.RunState) (
	*gent.ExecutionContext, error,
) {
	// docs:start restore-context
	restored, err := runner.Restore(ctx, state)
	if err != nil {
		return nil, err
	}
	if restored.Status != gent.RestoreReady {
		return nil, fmt.Errorf("restore needs attention: %s: %s", restored.Status, restored.Detail)
	}
	execCtx := restored.Context
	// A successful Restore transfers state ownership to execCtx. No work has run yet.
	// docs:end restore-context
	return execCtx, nil
}

func continueTask(runner *executor.Runner[string], execCtx *gent.ExecutionContext) (
	string, *gent.ExecutionResult, error,
) {
	// docs:start restore-continue
	answer, result, err := runner.Continue(execCtx)
	if err != nil {
		return "", nil, err
	}
	// NoActiveTurn means there is no unfinished task. Do not submit the old task again.
	return answer, result, nil
	// docs:end restore-continue
}

func replayArchive(ctx context.Context, runId string, saved StoredRun, codecs *gent.CodecRegistry) (
	*gent.RunView, error,
) {
	// docs:start archive-replay
	view := gent.NewRunView(runId)
	err := view.Replay(ctx, codecs, saved.read, gent.ReplayOptions{
		LastEventNumber: saved.Head,
		PageSize:        16,
	})
	if err != nil {
		return nil, err
	}
	// docs:end archive-replay
	return view, nil
}

func codecExample() (*gent.CodecRegistry, error) {
	// docs:start codec-register
	codecs := gent.NewCodecRegistry()
	if err := codecs.RegisterType("example:answer", 1, Answer{}); err != nil {
		return nil, err
	}
	// Register before encoding, decoding, or execution that can save this value.
	// docs:end codec-register
	return codecs, nil
}

func writeRunDisplay(w http.ResponseWriter, codecs *gent.CodecRegistry, view *gent.RunView) error {
	// docs:start archive-display
	displayJSON, err := codecs.MarshalRunViewDisplay(view)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	_, err = w.Write(displayJSON)
	return err
	// docs:end archive-display
}
