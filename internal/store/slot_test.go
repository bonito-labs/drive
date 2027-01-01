package store

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestDraftNamesDuringCommit(t *testing.T) {
	t.Parallel()
	a, d := person(t, fresh(t))
	plan := putFile(t, d, "docs/Plan.txt", "original", 0)
	_, on := drafted(t, a, d, "work")
	move(t, d, plan.Path, "docs/later.txt")

	// The draft still inherits the original name, even when the exact spelling misses.
	err := commitOps(on, put("docs/PLAN.txt", text("new")))
	refused := refusedAt(t, err, api.CodeExists, 0)
	if refused.Current == nil || refused.Current.ID != plan.ID {
		t.Fatalf("conflict with %+v, want %s", refused.Current, plan.ID)
	}

	newFile := put("docs/new.txt", text("new"))
	refusedAt(t, commitOps(on, newFile, put("docs/NEW.txt", text("other"))), api.CodeExists, 1)

	// Moving the file frees its old name and occupies the new one immediately.
	rename := api.Op{Kind: api.OpMove, Path: plan.Path, Base: plan.Rev, To: "docs/done.txt"}
	replace := put("docs/PLAN.txt", text("new"))
	refusedAt(t, commitOps(on, rename, replace, put("docs/DONE.txt", text("other"))), api.CodeExists, 2)
	must(t, commitOps(on, rename, replace))
	if entry(t, on, rename.To).ID != plan.ID || entry(t, on, replace.Path).ID == plan.ID {
		t.Fatal("the moved file and its replacement have the wrong IDs")
	}
}
