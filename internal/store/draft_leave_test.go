package store

import (
	"slices"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// A folder that the draft deleted, and that the drive moved out of the folder of
// the draft and back in, comes without a file that the drive deleted meanwhile.
func TestUpdateLeavesDeletedFilesGone(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), time.Now)
	defer s.Close()
	for _, p := range []string{"area/docs/gone.txt", "area/docs/stays.txt"} {
		save(t, d, p, 0, send(t, d, []byte(p)))
	}
	do := func(on api.Drive, op api.Op) {
		t.Helper()
		if _, err := on.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{op}}); err != nil {
			t.Fatal(err)
		}
	}
	move := func(on api.Drive, from, to string) {
		t.Helper()
		e, err := on.Stat(bg, from)
		if err != nil {
			t.Fatal(err)
		}
		do(on, api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: to})
	}
	remove := func(on api.Drive, p string) {
		t.Helper()
		e, err := on.Stat(bg, p)
		if err != nil {
			t.Fatal(err)
		}
		info, err := on.Info(bg)
		if err != nil {
			t.Fatal(err)
		}
		base := e.Rev
		if e.Kind == api.Folder {
			base = info.Seq
		}
		do(on, api.Op{Kind: api.OpDelete, ID: e.ID, Base: base})
	}
	whole, err := d.Info(bg)
	if err != nil {
		t.Fatal(err)
	}
	draft, err := a.CreateDraft(bg, whole.ID, api.DraftRequest{Name: "x", Folder: "area"})
	if err != nil {
		t.Fatal(err)
	}
	on, err := a.Open(bg, draft.ID)
	if err != nil {
		t.Fatal(err)
	}
	update := func() api.DraftReview {
		t.Helper()
		r, err := a.UpdateDraft(bg, draft.ID)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	e, err := on.Stat(bg, "area/docs/gone.txt")
	if err != nil {
		t.Fatal(err)
	}
	save(t, on, "area/docs/gone.txt", e.Rev, send(t, on, []byte("edited in the draft")))
	save(t, on, "area/other.txt", 0, send(t, on, []byte("other")))
	remove(on, "area/docs")
	remove(d, "area/docs/gone.txt")
	move(d, "area/docs", "docs")
	r := update()
	if _, err := a.AcceptDraft(bg, draft.ID, api.AcceptRequest{Key: "all", Seq: r.Seq, Base: r.Base}); err != nil {
		t.Fatal(err)
	}
	move(d, "docs", "area/back")
	if r := update(); len(r.Changed) != 0 {
		t.Errorf("changed: %+v", r.Changed)
	}
	var got [2][]string
	for i, on := range []api.Drive{on, d} {
		page, err := on.List(bg, api.ListOptions{Folder: "area", Recursive: true})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range page.Entries {
			got[i] = append(got[i], e.Path)
		}
	}
	if !slices.Equal(got[0], got[1]) {
		t.Errorf("the draft has %q and the drive %q", got[0], got[1])
	}
}

// A draft of one folder made a folder there, and so did the drive, with one that
// came from elsewhere. When both leave with the folder they are in, what the
// draft wrote stays where the draft can see it, and tells nothing of elsewhere.
func TestUpdateKeepsWorkInTheFolderOfTheDraft(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), time.Now)
	defer s.Close()
	for _, p := range []string{"area/sub/a.txt", "private/plans/x.txt"} {
		save(t, d, p, 0, send(t, d, []byte(p)))
	}
	whole, err := d.Info(bg)
	if err != nil {
		t.Fatal(err)
	}
	draft, err := a.CreateDraft(bg, whole.ID, api.DraftRequest{Name: "x", Folder: "area"})
	if err != nil {
		t.Fatal(err)
	}
	on, err := a.Open(bg, draft.ID)
	if err != nil {
		t.Fatal(err)
	}
	save(t, on, "area/sub/4/mine.txt", 0, send(t, on, []byte("mine")))
	for _, move := range [][2]string{{"private/plans", "area/sub/4"}, {"area/sub", "gone"}} {
		e, err := d.Stat(bg, move[0])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.Commit(bg, api.CommitRequest{Key: move[0], Ops: []api.Op{{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: move[1]}}}); err != nil {
			t.Fatal(err)
		}
	}
	r, err := a.UpdateDraft(bg, draft.ID)
	if err != nil {
		t.Fatal(err)
	}
	page, err := on.List(bg, api.ListOptions{Folder: "area", Recursive: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Entries) != 1 || page.Entries[0].Path != "area/mine.txt" || len(r.Changed) != 1 {
		t.Errorf("in the draft: %+v, to review: %+v", page.Entries, r.Changed)
	}
}
