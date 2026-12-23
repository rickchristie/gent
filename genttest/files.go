package genttest

import (
	_ "embed"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/internal/fixturefiles"
)

// MemoryAttachmentStore keeps immutable files by ID. Reads lists opened IDs in order.
// Writes returns each successful upload descriptor, including exact retries.
type MemoryAttachmentStore = fixturefiles.Store[gent.AttachmentRef]

// NewAttachmentStore creates an empty in-memory store shared by workers and readers in one test.
func NewAttachmentStore() *MemoryAttachmentStore {
	return fixturefiles.New(func(ref *gent.AttachmentRef) string { return ref.Id })
}

//go:embed testdata/sample.pdf
var samplePDF string

// SamplePDF returns independently owned bytes for a one-page PDF that a frontend can preview.
func SamplePDF() []byte { return []byte(samplePDF) }
