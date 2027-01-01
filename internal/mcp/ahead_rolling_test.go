package mcp

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestReadAheadIgnoresExtraBlocks(t *testing.T) {
	d, w := fileWriters()
	a := put(t, d, "a", "first\n")
	b := put(t, d, "b", "second\n")
	seen := &lookups{Drive: w, batch: func(got [][]byte) ([][]byte, error) {
		return append(got, []byte("extra")), nil
	}}
	changes := &batch{call: &call{Context: t.Context(), d: seen}, unread: []string{a.CID, b.CID}}
	for _, e := range []api.Entry{a, b} {
		data, err := changes.read(e)
		if err != nil {
			t.Fatal(err)
		}
		want(t, api.HashBlock(data), e.CID)
	}
	want(t, seen.batches, 1)
	want(t, seen.manifests+seen.blocks, 0)
}
