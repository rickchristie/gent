package search

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// A patch can move the last reference to an embedding between documents.
// Check that each new file and the live vector slice match a fresh, independent
// build after adds, deletes, overlapping replacements and whole-catalog clears.
func FuzzFlatCatalogUpdates(f *testing.F) {
	f.Add([]byte{2, 34, 3, 5, 6, 129, 47, 128, 48, 79, 1, 0})
	f.Add([]byte{1, 17, 33, 32, 68, 0, 252, 4, 5, 148})
	f.Add([]byte{65, 66, 18, 72, 114, 64, 36, 112, 128})
	f.Fuzz(func(t *testing.T, steps []byte) {
		if len(steps) > 48 {
			return
		}
		cfg := cacheConfig(t)
		cfg.MaxBytes = 4096
		p := newCacheProbe()
		cache := openTestCache(t, cfg)
		actual := NewFlatIndex(p, p, WithPersistentCache(cache))
		ctx := t.Context()
		docs := make(map[string]string)
		values := []string{"", "visit", "rent|visit", "visit:old", "visit:new",
			"extra|visit|extra", "rent|rent", "extra"}
		for i, step := range steps {
			id := string('a' + (step>>4)%4)
			next := string('a' + ((step>>4)+1)%4)
			doc := values[step%8]
			switch {
			case step == 0:
				clear(docs)
				require.NoError(t, actual.Sync(ctx, docs))
			case step&15 == 0 && step&64 != 0:
				delete(docs, id)
				delete(docs, next)
				require.NoError(t, actual.Remove(id, next, next))
			case step&15 == 0:
				delete(docs, id)
				require.NoError(t, actual.Remove(id))
			case step&64 != 0:
				other := values[(step>>1)%8]
				docs[id], docs[next] = doc, other
				require.NoError(t, actual.Add(ctx, map[string]string{id: doc, next: other}))
			case step&128 == 0:
				docs[id] = doc
				require.NoError(t, actual.Add(ctx, map[string]string{id: doc}))
			default:
				docs[id] = doc
				delete(docs, next)
				require.NoError(t, actual.Sync(ctx, docs))
			}
			probe := newCacheProbe()
			control := NewFlatIndex(probe, probe)
			require.NoError(t, control.Swap(ctx, docs))
			want := matches(t, control, "query")
			require.Equal(t, want, matches(t, actual, "query"), "live at step %d", i)
			require.Equal(t, control.ChunkCount(), actual.ChunkCount())
			// Reopen through a separate handle so a cached in-memory copy
			// cannot hide a missing record or a lost vector.
			require.NoError(t, cache.Close())
			cache = openTestCache(t, cfg)
			p = newCacheProbe()
			actual = NewFlatIndex(p, p, WithPersistentCache(cache))
			checkLoad(t, actual, true)
			require.Equal(t, want, matches(t, actual, "query"), "disk at step %d", i)
			require.Equal(t, control.ChunkCount(), actual.ChunkCount())
			require.Equal(t, indexingCalls{}, p.calls)
		}
	})
}
