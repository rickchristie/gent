package tt

import (
	"crypto/sha256"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/internal/fixturefiles"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Files() *fixturefiles.Store[gent.AttachmentRef] {
	return fixturefiles.New(func(r *gent.AttachmentRef) string { return r.Id })
}

// FileRef checks the generated UUID. Derive all other fields from the original test input.
func FileRef(t testing.TB, id, mime string, data []byte) *gent.AttachmentRef {
	t.Helper()
	parsed, err := uuid.Parse(id)
	require.NoError(t, err)
	assert.Equal(t, id, parsed.String())
	assert.Equal(t, uuid.Version(4), parsed.Version())
	assert.Equal(t, uuid.RFC4122, parsed.Variant())
	return &gent.AttachmentRef{Id: id, SHA256: fmt.Sprintf("%x", sha256.Sum256(data)),
		MIMEType: mime, SizeBytes: len(data)}
}
