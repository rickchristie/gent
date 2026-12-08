package examples

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"sync"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/executor"
)

// Commit is an application storage operation. It accepts bytes, position, and receipt atomically.
type ByteStore interface {
	Commit(ctx context.Context, batch *gent.SaveBatch, data, state []byte) error
}

// docs:start recorder-save
type BatchRecorder struct {
	Codecs *gent.CodecRegistry
	Store  ByteStore
	Every  uint64 // Optional event interval for runs with infrequent compaction.
}

func (recorder *BatchRecorder) Save(ctx context.Context, batch *gent.SaveBatch,
	captureRunStateSnapshot func() (*gent.RunState, error),
) error {
	data, err := recorder.Codecs.Marshal(batch)
	if err != nil {
		return err
	}
	var stateBytes []byte
	if batch.ShouldCaptureRunStateSnapshot(recorder.Every) {
		state, err := captureRunStateSnapshot()
		if err != nil {
			return err
		}
		stateBytes, err = recorder.Codecs.MarshalRunState(state)
		if err != nil {
			return err
		}
	}
	// Commit always stores the complete batch. A RunStateSnapshot can share that transaction.
	// The store checks the writer, previous position, and exact retry receipt before acceptance.
	return recorder.Store.Commit(ctx, batch, data, stateBytes)
}

// docs:end recorder-save

// MemoryStore is for tests and local examples. It does not survive a process exit.
// One process holds the writer; a distributed database must also check a writer lease.
type MemoryStore struct {
	mu   sync.Mutex
	runs map[string]*StoredRun
}

type StoredRun struct {
	Batches  []StoredBatch
	State    []byte
	Head     uint64
	Receipts map[string][]byte
}

type StoredBatch struct {
	Receipt gent.BatchReceipt
	Data    []byte
}

func NewMemoryStore() *MemoryStore { return &MemoryStore{runs: map[string]*StoredRun{}} }

func (store *MemoryStore) Commit(ctx context.Context, batch *gent.SaveBatch,
	data, state []byte,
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
	if previous, found := run.Receipts[batch.BatchId]; found {
		if !bytes.Equal(previous, data) {
			return fmt.Errorf("receipt %s has different bytes", batch.BatchId)
		}
		return nil
	}
	if run.Head != batch.PreviousEventSequenceNumber {
		return fmt.Errorf("stored head %d does not match %d", run.Head,
			batch.PreviousEventSequenceNumber)
	}
	row := StoredBatch{Receipt: batch.Receipt(), Data: data}
	run.Batches = append(run.Batches, row)
	run.Receipts[batch.BatchId] = data
	run.Head = row.Receipt.LastEventSequenceNumber
	if state != nil {
		run.State = state
	}
	return nil
}

// Read returns a stable container. Stored byte buffers are read-only.
func (store *MemoryStore) Read(runId string) StoredRun {
	store.mu.Lock()
	defer store.mu.Unlock()
	run := store.runs[runId]
	return StoredRun{Batches: append([]StoredBatch(nil), run.Batches...),
		State: run.State, Head: run.Head}
}

func replayBatches(runId string, saved []StoredBatch, codecs *gent.CodecRegistry) (
	*gent.RunState, error,
) {
	// docs:start restore-batches
	state := gent.NewRunState(runId)
	for _, row := range saved {
		result, err := state.ApplyStoredBatch(row.Data, &row.Receipt, codecs)
		if err != nil {
			return nil, err
		}
		if result.Status != gent.ApplyApplied && result.Status != gent.ApplyDuplicate {
			return nil, fmt.Errorf("replay needs attention: %s: %s", result.Status, result.Detail)
		}
	}
	// docs:end restore-batches
	return state, nil
}

func replayTail(data []byte, tail [][]byte, codecs *gent.CodecRegistry) (*gent.RunState, error) {
	// docs:start restore-state
	loaded, err := codecs.UnmarshalRunState(data)
	if err != nil {
		return nil, err
	}
	if loaded.Status != gent.RunStateReady {
		return nil, fmt.Errorf("state needs attention: %s: %s", loaded.Status, loaded.Detail)
	}
	state := loaded.State
	// Query storage for batches after state.LastAppliedEventSequenceNumber().
	// docs:end restore-state
	// docs:start restore-tail
	for _, data := range tail {
		result, err := state.ApplyStoredBatch(data, nil, codecs)
		if err != nil {
			return nil, err
		}
		if result.Status != gent.ApplyApplied && result.Status != gent.ApplyDuplicate {
			return nil, fmt.Errorf("tail needs attention: %s: %s", result.Status, result.Detail)
		}
	}
	// docs:end restore-tail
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

func replayArchive(runId string, saved StoredRun, codecs *gent.CodecRegistry) (
	*gent.RunView, error,
) {
	// docs:start archive-replay
	view := gent.NewRunView(runId)
	for _, row := range saved.Batches {
		result, err := view.ApplyStoredBatch(row.Data, &row.Receipt, codecs)
		if err != nil {
			return nil, err
		}
		if result.Status != gent.ApplyApplied {
			return nil, fmt.Errorf("archive replay %s: %s", result.Status, result.Detail)
		}
	}
	// A missing final row is visible only when we compare with the head from the same read.
	if view.LastAppliedEventSequenceNumber != saved.Head {
		return nil, fmt.Errorf("archive ends at %d, expected %d",
			view.LastAppliedEventSequenceNumber, saved.Head)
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
