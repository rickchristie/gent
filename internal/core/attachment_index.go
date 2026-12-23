package gent

import (
	"maps"
	"sync"
)

type fileCheck struct {
	size   int
	digest string
}

// An accepted reference proves that its file was available when Gent saved it. Keep that
// fact on the worker so a text-only Hook never needs to open a file. A new reference with
// an unknown ID, digest or size must pass a store read before publication.
type runFileIndex struct {
	mu       sync.RWMutex
	verified map[string]fileCheck
	task     map[string]fileCheck
}

func (index *runFileIndex) has(ref *AttachmentRef) bool {
	index.mu.RLock()
	defer index.mu.RUnlock()
	check, ok := index.verified[ref.Id]
	return ok && check == (fileCheck{ref.SizeBytes, ref.SHA256})
}

func (index *runFileIndex) add(ref *AttachmentRef) {
	index.mu.Lock()
	defer index.mu.Unlock()
	rememberFile(&index.verified, ref)
}

func rememberFile(files *map[string]fileCheck, part ContentPart) {
	ref, ok := part.(*AttachmentRef)
	if !ok || ref == nil {
		return
	}
	if *files == nil {
		*files = make(map[string]fileCheck)
	}
	(*files)[ref.Id] = fileCheck{ref.SizeBytes, ref.SHA256}
}

func (index *runFileIndex) setTask(task *Task) {
	var files map[string]fileCheck
	visit := func(part ContentPart) { rememberFile(&files, part) }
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
	data.visitRetainedParts(func(part ContentPart) { rememberFile(&files, part) })
	index.verified = files
}
