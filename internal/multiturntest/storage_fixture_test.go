package multiturntest

import (
	"io/fs"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/stretchr/testify/require"
)

func fixtureFile(t *testing.T, fixtures fs.FS, name string) []byte {
	t.Helper()
	data, err := fs.ReadFile(fixtures, name)
	require.NoError(t, err)
	return data
}

func fixtureState(t *testing.T, codecs *gent.CodecRegistry, data []byte) *gent.RunState {
	t.Helper()
	loaded, err := codecs.UnmarshalRunState(data)
	require.NoError(t, err)
	require.Equal(t, gent.RunStateReady, loaded.Status, loaded.Detail)
	return loaded.State
}

// Each Apply receives its own batch because successful replay transfers ownership.
func applyFixtureBatch(t *testing.T, codecs *gent.CodecRegistry, data []byte,
	apply func(*gent.SaveBatch, *gent.CodecRegistry) (*gent.ApplyStateResult, error),
	want gent.ApplyStateStatus,
) {
	t.Helper()
	var batch gent.SaveBatch
	require.NoError(t, codecs.Unmarshal(data, &batch))
	digest, err := gent.BatchDigest(&batch, codecs)
	require.NoError(t, err)
	require.Equal(t, batch.BatchId, digest)
	result, err := apply(&batch, codecs)
	require.NoError(t, err)
	require.Equal(t, &gent.ApplyStateResult{Status: want}, result)
}
