package mcp

import (
	"fmt"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/history"
)

func TestRestoreNamesTheMovedParent(t *testing.T) {
	const old, moved = "docs/plan.md", "archive/plan.md"
	for _, reuse := range []bool{false, true} {
		t.Run(fmt.Sprintf("reused=%t", reuse), func(t *testing.T) {
			d, a := pair(t)
			first := put(t, d, old, "first")
			put(t, d, old, "edited")
			a.ok("delete", in{"paths": []string{old}})
			a.ok("move", in{"from": "docs", "to": "archive"})
			args := in{"path": old}
			if reuse {
				put(t, d, old, "other")
				args["id"], args["rev"] = first.ID, first.Rev
			}
			reply := a.ok("restore", args, moved+": It came back")
			back, err := d.Stat(t.Context(), moved)
			if err != nil || back.ID != first.ID {
				t.Fatalf("restored entry: %+v, %v", back, err)
			}
			head := "Restored " + moved + ", 1 file."
			if reuse {
				want(t, content(t, d, old), "other")
				want(t, content(t, d, moved), "first")
				head = fmt.Sprintf("Restored %s to the content of rev %d, as new rev %d.", moved, first.Rev, back.Rev)
			} else {
				want(t, content(t, d, old), "(not_found)")
				want(t, content(t, d, moved), "edited")
			}
			line, _, _ := strings.Cut(reply, "\n")
			want(t, line, head)
		})
	}
}

func TestRestoreSummaryUsesTheCommittedRevision(t *testing.T) {
	d, a := pair(t)
	first := put(t, d, "plan.md", "first")
	put(t, d, first.Path, "edited")
	r, err := history.Restore(t.Context(), d, history.Moment{Path: first.Path, Rev: first.Rev}, history.Options{})
	if err != nil || len(r.Commits) != 1 {
		t.Fatal(r, err)
	}
	put(t, d, first.Path, "later")
	c := &call{Context: t.Context(), d: d}
	want(t, c.restored(first.Path, first.Rev, r), fmt.Sprintf("Restored plan.md to the content of rev %d, as new rev %d.\n", first.Rev, r.Commits[0]))

	a.ok("move", in{"from": first.Path, "to": "saved.md"})
	put(t, d, first.Path, "other")
	want(t, c.restored(first.Path, first.Rev, r), "Restored plan.md.\n")
}
