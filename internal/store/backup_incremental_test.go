package store

import (
	"bytes"
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// Read the existing backup without taking a fresh one first.
func restoreDrive(t *testing.T, backup string, owner *Account) api.Drive {
	t.Helper()
	to := t.TempDir()
	if lost, err := Restore(bg, backup, to, RestoreOptions{}); err != nil || lost != 0 {
		t.Fatal(lost, err)
	}
	s := open(t, to)
	t.Cleanup(func() { s.Close() })
	sound(t, s)
	d, err := (&Account{s: s, token: owner.token}).Open(bg, "Work")
	must(t, err)
	return d
}

// Count actual reads separately from the live store's work.
func backupReads(t *testing.T, s *Store, dir string, check bool, want BackupResult, beforeRead func(int64) error) {
	t.Helper()
	src, err := Attach(s.dir, Options{})
	must(t, err)
	defer src.Close()
	blocks := &brokenBlobs{Blobs: src.blobs, stop: beforeRead}
	src.blobs = blocks
	got, err := src.Backup(t.Context(), dir, check)
	must(t, err)
	if n := blocks.reads.Load(); got != want || n != int64(want.Copied) {
		t.Fatalf("backup %+v with %d source reads, want %+v with %d reads", got, n, want, want.Copied)
	}
}

func TestBackupSnapshotDuringWrites(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	old, next := noise(api.MaxInline+1), noise(api.MaxInline+2)
	first := save(t, d, "report.bin", 0, send(t, d, old))
	before := tell(t, d)
	dir := t.TempDir()

	// A block read comes after the database snapshot. Commit the replacement
	// and a new file before allowing that read to finish.
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	backupReads(t, s, dir, false, BackupResult{Blocks: 1, Copied: 1, Bytes: int64(len(old))}, func(n int64) error {
		if n != 1 {
			return nil
		}
		content, err := api.Upload(ctx, d, bytes.NewReader(next))
		if err != nil {
			return err
		}
		for _, op := range []api.Op{
			{Kind: api.OpPut, Path: first.Path, Base: first.Rev, Content: content},
			{Kind: api.OpPut, Path: "later.txt", Content: text("during backup")},
		} {
			if _, err := d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{op}}); err != nil {
				return err
			}
		}
		return nil
	})
	snapshot := restoreDrive(t, dir, a)
	if got := tell(t, snapshot); !reflect.DeepEqual(got, before) {
		t.Fatalf("backup included later writes: %+v", got.Log)
	}
	reads(t, snapshot, first.ID, 0, old)
	if _, err := snapshot.Stat(bg, "later.txt"); api.CodeOf(err) != api.CodeNotFound {
		t.Fatal("found later.txt in the first snapshot", err)
	}

	backupReads(t, s, dir, false, BackupResult{Blocks: 2, Copied: 1, Bytes: int64(len(next))}, func(int64) error { return nil })
	back := restoreDrive(t, dir, a)
	if got, want := tell(t, back), tell(t, d); !reflect.DeepEqual(got, want) {
		t.Fatalf("incremental backup has %+v, want %+v", got.Log, want.Log)
	}
	reads(t, back, first.ID, first.Rev, old)
	reads(t, back, first.ID, 0, next)
	reads(t, back, entry(t, back, "later.txt").ID, 0, []byte("during backup"))
}

func TestBackupReusesSharedBlocksAcrossMoves(t *testing.T) {
	s, owner, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	const tail = api.MaxInline + 1
	left := noise(api.BlockSize + tail)
	right := bytes.Clone(left)
	right[api.BlockSize] ^= 1
	a := save(t, d, "draft/art/raw/left.bin", 0, send(t, d, left))
	b := save(t, d, "draft/right.bin", 0, send(t, d, right))
	folder := entry(t, d, "draft/art/raw")
	before := listing(t, d, 0)
	dir := t.TempDir()
	count := func(int64) error { return nil }
	backupReads(t, s, dir, false, BackupResult{Blocks: 3, Copied: 3, Bytes: api.BlockSize + 2*tail}, count)

	// Moving the tree and then renaming a nested directory needs no new blocks.
	move(t, d, "draft", "archive/release")
	move(t, d, "archive/release/art", "archive/release/images")
	backupReads(t, s, dir, true, BackupResult{Blocks: 3}, count)
	back := restoreDrive(t, dir, owner)
	if got := listing(t, back, b.Rev); !reflect.DeepEqual(got, before) {
		t.Errorf("tree before the moves: %+v, want %+v", got, before)
	}
	if got, want := listing(t, back, 0), listing(t, d, 0); !reflect.DeepEqual(got, want) {
		t.Errorf("restored tree: %+v, want %+v", got, want)
	}
	moved := entry(t, back, "archive/release/images/raw/left.bin")
	if moved.ID != a.ID || moved.Parent != folder.ID || moved.Rev != a.Rev {
		t.Fatal("move changed file identity or revision", moved)
	}

	// The old tail stays in history. Only the replacement needs copying.
	edited := bytes.Clone(left)
	edited[len(edited)-1] ^= 1
	save(t, d, moved.Path, moved.Rev, send(t, d, edited))
	backupReads(t, s, dir, false, BackupResult{Blocks: 4, Copied: 1, Bytes: tail}, count)
	back = restoreDrive(t, dir, owner)
	reads(t, back, a.ID, a.Rev, left)
	reads(t, back, a.ID, 0, edited)
	reads(t, back, b.ID, 0, right)
}

func TestRestoreKeepsSameNamedFilesOnSeparateDrives(t *testing.T) {
	s, owner, work := owned(t, t.TempDir(), nil)
	defer s.Close()
	info, err := owner.CreateDrive(bg, "Personal")
	must(t, err)
	personal, err := owner.Open(bg, info.ID)
	must(t, err)
	const path = "shared/report.bin"
	left, right := noise(api.MaxInline+1), noise(api.MaxInline+1)
	w := save(t, work, path, 0, send(t, work, left))
	p := save(t, personal, path, 0, send(t, personal, right))
	back := restored(t, s, owner, t.TempDir())
	backWork, _ := sameHistory(t, work, back)
	backPersonal, _ := sameHistory(t, personal, back)
	check := func(d api.Drive, expected, other api.Entry, data []byte) {
		t.Helper()
		if got := entry(t, d, path); got.ID != expected.ID || got.Rev != expected.Rev {
			t.Fatalf("got %+v, want %+v", got, expected)
		}
		reads(t, d, expected.ID, 0, data)
		if _, err := d.StatID(bg, other.ID); api.CodeOf(err) != api.CodeNotFound {
			t.Fatal("stat of other drive's file", err)
		}
		if _, err := d.Manifest(bg, other.ID, other.Rev); api.CodeOf(err) != api.CodeNotFound {
			t.Fatal("manifest of other drive's file", err)
		}
	}
	// Edit opposite drives on the two servers and check the untouched files.
	changed := save(t, work, path, w.Rev, text("source work"))
	edited := save(t, backPersonal, path, p.Rev, text("restored personal"))
	check(personal, p, w, right)
	check(backWork, w, p, left)
	check(work, changed, p, []byte("source work"))
	check(backPersonal, edited, w, []byte("restored personal"))
	reads(t, backPersonal, p.ID, p.Rev, right)
}
