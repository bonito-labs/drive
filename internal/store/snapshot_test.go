package store

import (
	"path/filepath"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// stamped checks a page against Info, while nothing else writes.
func stamped(t *testing.T, d api.Drive, got *api.Snapshot, err error) {
	t.Helper()
	must(t, err)
	info, err := d.Info(bg)
	must(t, err)
	if want := (api.Snapshot{Epoch: info.Epoch, Seq: info.Seq}); got == nil || *got != want || want.Epoch == "" {
		t.Fatalf("snapshot %+v, want %+v", got, want)
	}
}

func snapshotListing(t *testing.T, d api.Drive, opt api.ListOptions, want int) api.EntryPage {
	t.Helper()
	page, err := d.List(bg, opt)
	stamped(t, d, page.Snapshot, err)
	if len(page.Entries) != want {
		t.Fatalf("%+v lists %d entries, want %d", opt, len(page.Entries), want)
	}
	return page
}

func TestPagesCarryTheirSnapshot(t *testing.T) {
	a, d := person(t, fresh(t))
	changed := func(d api.Drive, after int64) {
		t.Helper()
		page, err := d.Changes(bg, after, 1)
		stamped(t, d, page.Snapshot, err)
	}
	snapshotListing(t, d, api.ListOptions{}, 0)
	changed(d, 0)

	first := putFile(t, d, "a.md", "a", 0)
	putFile(t, d, "shared/b.md", "b", 0)
	must(t, commitOps(d, api.Op{Kind: api.OpDelete, ID: first.ID, Base: first.Rev}))
	snapshotListing(t, d, api.ListOptions{Recursive: true}, 2)
	snapshotListing(t, d, api.ListOptions{Recursive: true, AsOf: first.Rev}, 1)
	snapshotListing(t, d, api.ListOptions{Recursive: true, AsOf: 1 << 40}, 2)
	snapshotListing(t, d, api.ListOptions{Deleted: true}, 1)
	snapshotListing(t, d, api.ListOptions{Deleted: true, AsOf: first.Rev}, 0)
	changed(d, 0)
	changed(d, 1<<40)

	_, scoped := agent(t, a, d, "shared", 0)
	snapshotListing(t, scoped, api.ListOptions{Recursive: true}, 2)
	snapshotListing(t, scoped, api.ListOptions{AsOf: first.Rev}, 0) // before its folder was there
	changed(scoped, 0)

	_, draft := drafted(t, a, d, "try")
	putFile(t, draft, "c.md", "c", 0)
	page := snapshotListing(t, draft, api.ListOptions{Recursive: true}, 3)
	changed(draft, 0)
	if on := snapshotListing(t, d, api.ListOptions{}, 1); on.Snapshot.Seq >= page.Snapshot.Seq {
		t.Fatalf("the draft is at %d and its drive at %d", page.Snapshot.Seq, on.Snapshot.Seq)
	}
}

func TestSnapshotShowsARestoreBetweenPages(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	putFile(t, d, "a.md", "a", 0)
	putFile(t, d, "b.md", "b", 0)
	one := snapshotListing(t, d, api.ListOptions{Limit: 1}, 1)
	feed, err := d.Changes(bg, 0, 1)
	stamped(t, d, feed.Snapshot, err)
	if one.Cursor == "" || !feed.More {
		t.Fatalf("one page has it all: %+v, %+v", one, feed)
	}

	backup, to := filepath.Join(t.TempDir(), "backup"), filepath.Join(t.TempDir(), "new")
	_, err = s.Backup(bg, backup, false)
	must(t, err)
	_, err = Restore(bg, backup, to, RestoreOptions{})
	must(t, err)
	r := open(t, to)
	defer r.Close()
	back, err := (&Account{s: r, token: a.token}).Open(bg, d.(*Drive).id)
	must(t, err)

	two := snapshotListing(t, back, api.ListOptions{Limit: 1, Cursor: one.Cursor, AsOf: one.Snapshot.Seq}, 1)
	rest, err := back.Changes(bg, feed.Next, 1)
	stamped(t, back, rest.Snapshot, err)
	if two.Snapshot.Epoch == one.Snapshot.Epoch || rest.Snapshot.Epoch == feed.Snapshot.Epoch {
		t.Fatal("the restored server has the same epoch")
	}
}
