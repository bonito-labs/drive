package store

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestDraftAcceptOnlyTheKeptCopy(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	a, drive := person(t, s)
	paths := []string{"a.txt", "b.txt", "open.txt"}
	base := map[string]api.Entry{}
	for _, p := range paths {
		base[p] = putFile(t, drive, p, "base\n", 0)
	}
	draft, on := drafted(t, a, drive, "work")
	_, other := drafted(t, a, drive, "other")
	for _, p := range paths {
		putFile(t, on, p, "mine\n", base[p].Rev)
		putFile(t, drive, p, "theirs "+p+"\n", base[p].Rev)
	}
	r, err := a.UpdateDraft(bg, draft.ID)
	must(t, err)
	copies := map[string]api.Entry{}
	for _, c := range r.Changed {
		if c.Conflict == nil {
			t.Fatalf("want conflict at %s", c.Entry.Path)
		}
		copies[c.Entry.Path] = *c.Conflict
	}
	for _, p := range paths {
		if copies[p].ID == "" {
			t.Fatalf("missing conflict copy for %s", p)
		}
	}
	for _, p := range paths[:2] {
		move(t, on, copies[p].Path, "kept-"+p)
		e, err := on.Stat(bg, p)
		must(t, err)
		putFile(t, on, p, "theirs "+p+"\n", e.Rev)
	}
	r, err = a.UpdateDraft(bg, draft.ID)
	must(t, err)
	if len(r.Changed) != 3 {
		t.Fatalf("want two kept copies and an open conflict, got %+v", r.Changed)
	}

	// Generated copy IDs normally differ. Mirror a row under another draft
	// to check that accepting one ID cannot remove it from both drafts.
	workID, otherID := on.(*Drive).n, other.(*Drive).n
	must(t, s.write(bg, func(tx *txn) error {
		return tx.exec(`INSERT INTO conflicts (drive, id, copy, base, reason)
			SELECT ?, id, copy, base, reason FROM conflicts WHERE drive = ? AND id = ?`,
			otherID, workID, base["a.txt"].ID)
	}))
	check := func(draftID int64, p, want string) {
		t.Helper()
		var got string
		var found bool
		must(t, s.read(bg, func(q *conn) error {
			var err error
			found, err = q.get(`SELECT copy FROM conflicts WHERE drive = ? AND id = ?`,
				[]any{draftID, base[p].ID}, &got)
			return err
		}))
		if found != (want != "") || got != want {
			t.Errorf("draft %d, %s: conflict copy %q, want %q", draftID, p, got, want)
		}
	}
	for _, p := range paths {
		check(workID, p, copies[p].ID)
	}
	check(otherID, "a.txt", copies["a.txt"].ID)
	done, err := a.AcceptDraft(bg, draft.ID, api.AcceptRequest{
		Key: api.NewKey(), Seq: r.Seq, Base: r.Base, Only: []string{copies["a.txt"].ID},
	})
	must(t, err)
	if done.Accepted != 1 || len(done.Left) != 0 {
		t.Fatalf("accepted %+v", done)
	}
	check(workID, "a.txt", "")
	check(workID, "b.txt", copies["b.txt"].ID)
	check(workID, "open.txt", copies["open.txt"].ID)
	check(otherID, "a.txt", copies["a.txt"].ID)
	kept, err := drive.Stat(bg, "kept-a.txt")
	must(t, err)
	if kept.ID != copies["a.txt"].ID {
		t.Fatalf("accepted %s, want %s", kept.ID, copies["a.txt"].ID)
	}
	reads(t, drive, kept.ID, 0, []byte("theirs a.txt\n"))
	if _, err := drive.Stat(bg, "kept-b.txt"); api.CodeOf(err) != api.CodeNotFound {
		t.Fatalf("unpicked copy on drive: %v", err)
	}
	reads(t, on, copies["b.txt"].ID, 0, []byte("theirs b.txt\n"))
	reads(t, on, copies["open.txt"].ID, 0, []byte("theirs open.txt\n"))
}
