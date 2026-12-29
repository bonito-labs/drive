package store

import (
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestAcceptEditWithABlockedFolderMove(t *testing.T) {
	d := newDailyDraft(t, "live/order.txt", "note.txt", "archive/old.txt")
	d.write(d.on, "live/order.txt", "approved\n")
	d.move(d.on, "archive", "prior")
	d.move(d.on, "live", "archive")
	d.write(d.on, "note.txt", "unrelated\n")
	order := d.stat(d.on, "archive/order.txt")
	folder := d.stat(d.on, "archive")
	note := d.stat(d.on, "note.txt")
	done := d.accept(d.review(4), 1, 2, folder.ID, order.ID, note.ID)
	if left := done.Left[1]; left.Entry.ID != order.ID || left.Entry.Path != order.Path || !strings.Contains(left.Reason, "live/order.txt") {
		t.Errorf("expected to keep the edit at %s in the draft, got %+v", order.Path, left)
	}
	d.reads(d.drive, "live/order.txt", "line\n")
	d.reads(d.drive, "archive/old.txt", "line\n")
	d.reads(d.drive, "note.txt", "unrelated\n")
	d.reads(d.on, order.Path, "approved\n")

	d.accept(d.review(3), 3, 0)
	d.reads(d.drive, order.Path, "approved\n")
	d.reads(d.drive, "prior/old.txt", "line\n")
	d.review(0)
}

func TestAcceptEditWhenFolderMoveIsBlockedAfterReview(t *testing.T) {
	d := newDailyDraft(t, "live/order.txt", "archive")
	d.write(d.on, "live/order.txt", "approved\n")
	d.write(d.on, "archive", "draft edit\n")
	d.move(d.on, "archive", "previous")
	d.move(d.on, "live", "archive")
	r := d.review(3)
	var only []string
	for _, change := range r.Changed {
		only = append(only, change.Entry.ID)
	}

	// This conflict prevents the draft from freeing the destination.
	d.write(d.drive, "archive", "parent edit\n")
	done := d.accept(r, 0, 3, only...)
	if done.Seq != 0 {
		t.Errorf("unexpected parent commit %d", done.Seq)
	}
	d.reads(d.drive, "archive", "parent edit\n")
	d.reads(d.drive, "live/order.txt", "line\n")
	d.reads(d.on, "archive/order.txt", "approved\n")
}

func TestAcceptEditWithAnAncestorNameReused(t *testing.T) {
	d := newDailyDraft(t, "team/reports/order.txt")
	d.write(d.on, "team/reports/order.txt", "approved\n")
	d.move(d.on, "team", "archive")
	d.do(d.on, api.Op{Kind: api.OpMkdir, Path: "team"})
	d.move(d.on, "archive/reports", "team/reports")
	order := d.stat(d.on, "team/reports/order.txt")
	archive := d.stat(d.on, "archive")

	// The path in the review matches the old one, but the second move
	// is needed to keep it there when accepting the first.
	done := d.accept(d.review(4), 2, 1, archive.ID, order.ID)
	if done.Left[0].Entry.ID != order.ID {
		t.Errorf("left %+v, want the order", done.Left)
	}
	d.reads(d.drive, "archive/reports/order.txt", "line\n")
	d.reads(d.on, order.Path, "approved\n")
}
