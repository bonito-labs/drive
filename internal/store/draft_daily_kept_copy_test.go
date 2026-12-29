package store

import (
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

type dailyDraft struct {
	*testing.T
	a         *Account
	id        string
	drive, on api.Drive
}

func newDailyDraft(t *testing.T, files ...string) *dailyDraft {
	t.Helper()
	s, a, drive := owned(t, t.TempDir(), time.Now)
	t.Cleanup(func() { s.Close() })
	d := &dailyDraft{T: t, a: a, drive: drive}
	for _, p := range files {
		d.write(drive, p, "line\n")
	}
	draft, on := drafted(t, a, drive, "x")
	d.id, d.on = draft.ID, on
	return d
}

func (d *dailyDraft) stat(on api.Drive, p string) api.Entry {
	d.Helper()
	e, err := on.Stat(bg, p)
	if err != nil {
		d.Fatalf("stat %s: %v", p, err)
	}
	return e
}

func (d *dailyDraft) do(on api.Drive, ops ...api.Op) {
	d.Helper()
	if _, err := on.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: ops, Deletes: api.GuardMeant}); err != nil {
		d.Fatal(err)
	}
}

func (d *dailyDraft) write(on api.Drive, p, text string) {
	d.Helper()
	op := api.Op{Kind: api.OpPut, Path: p, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}}
	if e, err := on.Stat(bg, p); err == nil {
		op.Base = e.Rev
	} else if api.CodeOf(err) != api.CodeNotFound {
		d.Fatal(err)
	}
	d.do(on, op)
}

func (d *dailyDraft) move(on api.Drive, from, to string) {
	d.Helper()
	e := d.stat(on, from)
	d.do(on, api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: to})
}

func (d *dailyDraft) reads(on api.Drive, p, want string) {
	d.Helper()
	reads(d.T, on, d.stat(on, p).ID, 0, []byte(want))
}

func (d *dailyDraft) review(changes int) api.DraftReview {
	d.Helper()
	r, err := d.a.UpdateDraft(bg, d.id)
	if err != nil || len(r.Changed) != changes {
		d.Fatalf("want %d changes, got %+v, %v", changes, r.Changed, err)
	}
	return r
}

func (d *dailyDraft) accept(r api.DraftReview, count, left int, only ...string) api.Acceptance {
	d.Helper()
	done, err := d.a.AcceptDraft(bg, d.id, api.AcceptRequest{Key: api.NewKey(), Seq: r.Seq, Base: r.Base, Only: only})
	if err != nil || done.Accepted != count || len(done.Left) != left {
		d.Fatalf("want %d accepted and %d left, got %+v, %v", count, left, done, err)
	}
	return done
}

// keepBoth ends a conflict by taking the drive's version, and keeping the copy
// under a name of its own.
func (d *dailyDraft) keepBoth() {
	d.Helper()
	d.write(d.on, "a.txt", "mine\n")
	d.write(d.drive, "a.txt", "theirs\n")
	r := d.review(1)
	if r.Changed[0].Conflict == nil {
		d.Fatalf("no conflict: %+v", r.Changed[0])
	}
	d.move(d.on, r.Changed[0].Conflict.Path, "kept.txt")
	d.write(d.on, "a.txt", "theirs\n")
}

func TestDailyEditAfterTheKeptCopyIsAccepted(t *testing.T) {
	d := newDailyDraft(t, "a.txt", "b.txt")
	d.keepBoth()
	d.write(d.on, "b.txt", "later\n")
	d.accept(d.review(2), 1, 0, d.stat(d.on, "kept.txt").ID)

	d.write(d.on, "a.txt", "next\n")
	r := d.review(2)
	if c := r.Changed[0]; c.Conflict != nil {
		t.Errorf("only the draft changed a.txt, and the review says: %s Its copy is %s, which the drive has as a file.", c.Reason, c.Conflict.Path)
	}
	d.accept(r, 2, 0)
	d.reads(d.drive, "a.txt", "next\n")
	d.reads(d.drive, "kept.txt", "theirs\n")
}

func TestDailyNewConflictLeavesTheKeptCopy(t *testing.T) {
	d := newDailyDraft(t, "a.txt")
	d.keepBoth()
	d.accept(d.review(1), 1, 0)

	d.write(d.on, "a.txt", "mine again\n")
	d.write(d.drive, "a.txt", "theirs again\n")
	r := d.review(1)
	c := r.Changed[0].Conflict
	if c == nil {
		t.Fatalf("no conflict: %+v", r.Changed[0])
	}
	d.reads(d.on, "kept.txt", "theirs\n")
	d.reads(d.on, c.Path, "theirs again\n")
	d.write(d.on, "a.txt", "both\n")
	d.do(d.on, api.Op{Kind: api.OpDelete, ID: c.ID, Base: c.Rev})
	d.accept(d.review(1), 1, 0)
	d.reads(d.drive, "a.txt", "both\n")
	d.reads(d.drive, "kept.txt", "theirs\n")
}

func TestDailyOpenConflictOutlivesOtherAccepts(t *testing.T) {
	d := newDailyDraft(t, "a.txt", "b.txt")
	d.write(d.on, "a.txt", "mine\n")
	d.write(d.on, "b.txt", "edited\n")
	d.write(d.drive, "a.txt", "theirs\n")
	d.accept(d.review(2), 1, 1)

	r := d.review(1)
	c := r.Changed[0].Conflict
	if c == nil {
		t.Fatal("the conflict is over, and nobody settled it")
	}
	d.accept(r, 0, 1)
	d.reads(d.drive, "a.txt", "theirs\n")
	d.reads(d.drive, "b.txt", "edited\n")
	d.write(d.on, "a.txt", "both\n")
	d.do(d.on, api.Op{Kind: api.OpDelete, ID: c.ID, Base: c.Rev})
	d.accept(d.review(1), 1, 0)
	d.reads(d.drive, "a.txt", "both\n")
	d.review(0)
}
