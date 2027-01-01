package store

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// Each move follows a put in the same commit. Both operations must see the
// revision before the commit, including when it belongs to a draft's parent.
func TestMovesAfterPutsUseTheOriginalRevision(t *testing.T) {
	for _, where := range []string{"drive", "draft"} {
		t.Run(where, func(t *testing.T) {
			a, d := person(t, fresh(t))
			old := putFile(t, d, "old", "before", 0)
			if where == "draft" {
				_, d = drafted(t, a, d, "work")
			}
			must(t, commitOps(d,
				put("new", text("created")),
				api.Op{Kind: api.OpPut, Path: "old", Content: text("edited"), Base: old.Rev},
				api.Op{Kind: api.OpMove, Path: "new", To: "created"},
				api.Op{Kind: api.OpMove, Path: "old", To: "edited", Base: old.Rev},
			))
			page, err := d.Changes(bg, old.Rev, 0)
			must(t, err)
			if len(page.Changes) != 4 {
				t.Fatalf("got %d changes, want 4", len(page.Changes))
			}
			for i, want := range []int64{0, old.Rev, 0, old.Rev} {
				if got := page.Changes[i].PrevRev; got != want {
					t.Fatalf("change %d has previous revision %d, want %d", i, got, want)
				}
			}
			for i, path := range []string{"created", "edited"} {
				got, err := d.Stat(bg, path)
				must(t, err)
				if got.ID != page.Changes[i].Entry.ID || got.CID != page.Changes[i].Entry.CID {
					t.Fatalf("%s lost its identity or content after moving", path)
				}
			}
		})
	}
}
