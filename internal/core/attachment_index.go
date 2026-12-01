package gent

import (
	"maps"
	"sync"
)

// An accepted reference proves that its file was available when Gent saved it. Keep that
// fact on the worker so a text-only Hook never needs to open a file. A new reference with
// an unknown ID or a different length must pass a store read before publication.
type runFileIndex struct {
	mu       sync.RWMutex
	verified map[string]int64
	task     map[string]int64
}

func (index *runFileIndex) has(ref *AttachmentRef) bool {
	index.mu.RLock()
	defer index.mu.RUnlock()
	size, ok := index.verified[ref.Id]
	return ok && size == ref.SizeBytes
}

func (index *runFileIndex) add(ref *AttachmentRef) {
	index.mu.Lock()
	defer index.mu.Unlock()
	addFileSize(&index.verified, ref)
}

func addFileSize(sizes *map[string]int64, part ContentPart) {
	ref, ok := part.(*AttachmentRef)
	if !ok || ref == nil {
		return
	}
	if *sizes == nil {
		*sizes = make(map[string]int64)
	}
	(*sizes)[ref.Id] = ref.SizeBytes
}

func (index *runFileIndex) setTask(task *Task) {
	var files map[string]int64
	visit := func(part ContentPart) { addFileSize(&files, part) }
	visitMessages(task.Instructions, visit)
	visitMessages(task.Messages, visit)
	index.mu.Lock()
	index.task = files
	index.mu.Unlock()
}

// Drop discarded IDs at compaction and turn boundaries. An accepted task can still be
// inspected after all its messages leave selected history, so retain its descriptors too.
// A fresh worker builds this index from accepted metadata without contacting the store.
func (index *runFileIndex) retain(data *runStateData, restored bool) {
	index.mu.Lock()
	defer index.mu.Unlock()
	if !restored && len(index.verified) == 0 && len(index.task) == 0 {
		return
	}
	files := maps.Clone(index.task)
	data.visitRetainedParts(func(part ContentPart) { addFileSize(&files, part) })
	index.verified = files
}
