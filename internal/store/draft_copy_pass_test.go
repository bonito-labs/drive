package store

import (
	"database/sql"
	"slices"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestAcceptedCopyIsForgottenByAllThatNameIt(t *testing.T) {
	d := newDailyDraft(t, "a.txt", "b.txt", "c.txt")
	d.keepBoth()
	d.write(d.on, "c.txt", "mine\n")
	d.write(d.drive, "c.txt", "theirs\n")
	r := d.review(2)

	// Updates give every file a copy of its own, so a second name for one is made here.
	on, kept, b := d.on.(*Drive), d.stat(d.on, "kept.txt").ID, d.stat(d.on, "b.txt").ID
	must(t, on.s.write(bg, func(tx *txn) error {
		return tx.exec(`INSERT INTO conflicts (drive, id, copy, base, reason) SELECT drive, ?, copy, base, reason FROM conflicts WHERE drive = ? AND copy = ?`, b, on.n, kept)
	}))
	named := func() (ids []string) {
		t.Helper()
		must(t, on.s.read(bg, func(q *conn) error {
			return q.each(`SELECT id FROM conflicts WHERE drive = ? ORDER BY id`, []any{on.n}, func(rows *sql.Rows) (bool, error) {
				var id string
				err := rows.Scan(&id)
				ids = append(ids, id)
				return true, err
			})
		}))
		return ids
	}
	if got := named(); len(got) != 3 {
		t.Fatalf("want conflicts of three files, got %q", got)
	}
	d.accept(r, 1, 1)
	if got, want := named(), []string{d.stat(d.on, "c.txt").ID}; !slices.Equal(got, want) {
		t.Errorf("conflicts of %q are left, want %q", got, want)
	}
	if d.review(1).Changed[0].Conflict == nil {
		t.Error("the conflict of c.txt is over, and nobody settled it")
	}
	d.reads(d.drive, "kept.txt", "theirs\n")
}

func TestRestoredFileLeavesTheAcceptedCopy(t *testing.T) {
	d := newDailyDraft(t, "a.txt")
	d.write(d.on, "a.txt", "mine\n")
	d.write(d.drive, "a.txt", "theirs\n")
	r := d.review(1)
	if r.Changed[0].Conflict == nil {
		t.Fatalf("no conflict: %+v", r.Changed[0])
	}
	d.move(d.on, r.Changed[0].Conflict.Path, "kept.txt")
	a, kept := d.stat(d.on, "a.txt"), d.stat(d.on, "kept.txt").ID
	d.do(d.on, api.Op{Kind: api.OpDelete, ID: a.ID, Base: a.Rev})
	d.accept(d.review(2), 1, 0, kept) // the delete stays in the draft

	trash, err := d.on.List(bg, api.ListOptions{Deleted: true})
	must(t, err)
	at := slices.IndexFunc(trash.Entries, func(e api.Entry) bool { return e.ID == a.ID })
	if at < 0 {
		t.Fatalf("a.txt is not in the trash: %+v", trash.Entries)
	}
	d.do(d.on, api.Op{Kind: api.OpRestore, ID: a.ID, Base: trash.Entries[at].Rev})
	d.write(d.drive, "a.txt", "theirs again\n")
	c := d.review(1).Changed[0].Conflict
	if c == nil {
		t.Fatal("both changed a.txt, and the review has no conflict")
	}
	if c.ID == kept {
		t.Error("the conflict took the accepted file as its copy")
	}
	d.reads(d.on, c.Path, "theirs again\n")
	d.reads(d.on, "kept.txt", "theirs\n")
	d.reads(d.drive, "kept.txt", "theirs\n")
}
