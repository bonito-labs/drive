package search

import (
	"math/rand/v2"
	"slices"
	"testing"
)

func TestPostingLists(t *testing.T) {
	r := rand.New(rand.NewPCG(8, 8))
	for range 3000 {
		total := 2 + r.IntN([]int{10, 1000, 200_000}[r.IntN(3)])
		step := 1 + r.IntN([]int{2, 50, total}[r.IntN(3)])
		var docs, tfs []uint32
		for d := r.IntN(step); d < total && len(docs) < 500; d += 1 + r.IntN(step) {
			docs = append(docs, uint32(d))
			tfs = append(tfs, []uint32{1, 1, 2, 7, 1 << 20, 1<<32 - 1}[r.IntN(6)])
		}
		if len(docs) == 0 {
			continue
		}
		list := appendList(nil, docs, tfs, total)
		var gotDocs, gotTFs []uint32
		ok := decodeList(list, len(docs), total, func(d, tf uint32) { gotDocs, gotTFs = append(gotDocs, d), append(gotTFs, tf) })
		if !ok || !slices.Equal(gotDocs, docs) || !slices.Equal(gotTFs, tfs) {
			t.Fatalf("%d of %d: %v %v %v", len(docs), total, ok, gotDocs, docs)
		}
		// A damaged list is refused or gives documents of the segment in order.
		bad := slices.Clone(list)
		if r.IntN(2) == 0 {
			bad = bad[:r.IntN(len(bad))]
		} else {
			bad[r.IntN(len(bad))] ^= byte(1 + r.IntN(255))
		}
		last := -1
		decodeList(bad, len(docs), total, func(d, _ uint32) {
			if int(d) <= last || int(d) >= total {
				t.Fatalf("document %d after %d of %d", d, last, total)
			}
			last = int(d)
		})
	}
}
