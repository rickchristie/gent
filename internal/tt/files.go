package tt

import (
	"crypto/sha256"
	"fmt"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/internal/fixturefiles"
)

func Files() *fixturefiles.Store[gent.AttachmentRef] {
	return fixturefiles.New(func(r *gent.AttachmentRef) [2]string { return [2]string{r.RunId, r.Id} })
}

// FileRef gives tests the saved identity for the bytes their fixture supplied.
func FileRef(run, mime string, data []byte) *gent.AttachmentRef {
	return &gent.AttachmentRef{RunId: run, Id: fmt.Sprintf("%x", sha256.Sum256(data)),
		MIMEType: mime, SizeBytes: int64(len(data))}
}
