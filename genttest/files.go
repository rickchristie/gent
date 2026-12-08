package genttest

import (
	_ "embed"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/internal/fixturefiles"
)

// MemoryAttachmentStore stores exact retries once per run and file ID. Reads returns the
// ordered (run ID, file ID) pairs opened by the model, inspector or application.
type MemoryAttachmentStore = fixturefiles.Store[gent.AttachmentRef]

// NewAttachmentStore creates an empty in-memory store shared by workers and readers in one test.
func NewAttachmentStore() *MemoryAttachmentStore {
	return fixturefiles.New(func(ref *gent.AttachmentRef) [2]string {
		return [2]string{ref.RunId, ref.Id}
	})
}

//go:embed testdata/sample.pdf
var samplePDF string

// SamplePDF returns independently owned bytes for a one-page PDF that a frontend can preview.
func SamplePDF() []byte { return []byte(samplePDF) }
