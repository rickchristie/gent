package policy

import (
	"testing"

	"github.com/rickchristie/gent/search"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A top-K source discards hits before fusion. An ID tie break in the fuser cannot
// recover a policy that was already lost at the lexical cutoff.
func TestPolicyLexicalCutoff(t *testing.T) {
	type input struct {
		disk, snippets bool
	}
	type expected struct {
		initial, edited []search.SearchResult
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	// Pin scores, highlights and UTF-8 byte positions independently of the index under test.
	const body = "Café 🏡 deposit and sewa deposit"
	const highlight = "Café 🏡 <mark>deposit</mark> and sewa <mark>deposit</mark>"
	hit := func(id, snippet string, start int, score, ceiling float64) search.SearchResult {
		return search.SearchResult{
			Id: id, Score: score, Snippet: snippet,
			SnippetLocation: &search.SnippetLocation{Field: "fullcontent", Start: start},
			Metadata:        map[string]any{search.TheoreticalMaxKey: ceiling},
		}
	}
	want := func(short, long string) expected {
		return expected{
			initial: []search.SearchResult{
				hit("z", short, 0, 0.007715279084695393, 0.2937690637739497),
				hit("a", long, 11, 0.005455526159534853, 0.2937690637739497),
				hit("b", long, 11, 0.005455526159534853, 0.2937690637739497),
			},
			edited: []search.SearchResult{
				hit("a", long, 11, 0.00471047804398734, 0.40110742494670015),
				hit("b", long, 11, 0.00471047804398734, 0.40110742494670015),
			},
		}
	}
	full, locations := want("<mark>deposit</mark>", highlight), want("", "")
	for _, tc := range []testCase{
		{"memory", input{false, true}, full},
		{"disk", input{true, true}, full},
		{"memory locations", input{false, false}, locations},
		{"disk locations", input{true, false}, locations},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			opts := []search.BleveOption{
				search.WithBleveSnippetText(tc.input.snippets), search.WithKneeTruncation(false),
			}
			if tc.input.disk {
				opts = append(opts, search.WithBlevePersistentCache(search.BleveCacheConfig{
					Path: t.TempDir(), IndexVersion: "policy",
				}))
			}
			open := func() *search.BleveIndex[*Policy] {
				t.Helper()
				idx, err := search.NewBleveIndex(&PolicyBleveAdapter{}, opts...)
				require.NoError(t, err)
				t.Cleanup(func() { assert.NoError(t, idx.Close()) })
				return idx
			}
			index := open()
			check := func(hits []search.SearchResult) {
				t.Helper()
				for _, limit := range []int{1, 2, 10} {
					got, err := index.Search(ctx, "deposit", limit)
					require.NoError(t, err)
					assert.Equal(t, hits[:min(limit, len(hits))], got)
				}
			}
			verify := func(hits []search.SearchResult) {
				t.Helper()
				check(hits)
				if tc.input.disk {
					require.NoError(t, index.Close())
					index = open()
					ok, err := index.Load(ctx)
					require.NoError(t, err)
					require.True(t, ok)
					check(hits)
				}
			}
			// Put the first tied ID in a later segment, then change which ID wins.
			require.NoError(t, index.Add(ctx, map[string]*Policy{"b": {Id: "b", FullContent: body}}))
			require.NoError(t, index.Add(ctx, map[string]*Policy{
				"z": {Id: "z", FullContent: "deposit"},
			}))
			require.NoError(t, index.Add(ctx, map[string]*Policy{"a": {Id: "a", FullContent: body}}))
			verify(tc.expected.initial)
			require.NoError(t, index.Remove("z"))
			require.NoError(t, index.Add(ctx, map[string]*Policy{"a": {Id: "a", FullContent: "visit"}}))
			require.NoError(t, index.Add(ctx, map[string]*Policy{"a": {Id: "a", FullContent: body}}))
			verify(tc.expected.edited)
		})
	}
}
