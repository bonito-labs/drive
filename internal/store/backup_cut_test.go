package store

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func refuseBackupIdentityChange(t *testing.T, incoming *Store, dir string) {
	t.Helper()
	before := filesIn(t, dir)
	disk := incoming.blobs
	reads := &brokenBlobs{Blobs: disk, stop: func(int64) error { return nil }}
	incoming.blobs = reads
	_, err := incoming.Backup(bg, dir, false)
	incoming.blobs = disk
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "new folder") || reads.reads.Load() != 0 {
		t.Fatal("did not refuse the identity change before copying blocks:", err)
	}
	if !maps.Equal(before, filesIn(t, dir)) {
		t.Fatal("refusing the backup changed files in the destination")
	}
}

func unpublished(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(dir, databaseFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("database published too soon:", err)
	}
}

func TestBackupCutDuringPublication(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	other, _, _ := owned(t, t.TempDir(), nil)
	defer other.Close()
	putBeside(t, s.dir, "first")
	info, err := d.Info(bg)
	if err != nil {
		t.Fatal(err)
	}
	file := save(t, d, "notes.md", 0, text("original"))
	want := map[string][]byte{file.ID: []byte("original")}
	made := t.TempDir()
	if _, err := s.Backup(bg, made, false); err != nil {
		t.Fatal(err)
	}

	// Recreate each on-disk state without running the interrupted copy's defers.
	order := append(slices.Clone(beside), databaseFile)
	for cut, point := range append([]string{"staged"}, order...) {
		t.Run(point, func(t *testing.T) {
			dir := t.TempDir()
			leaveFile(t, nil, dir, "lock")
			if _, err := NewDisk(filepath.Join(dir, "blocks")); err != nil {
				t.Fatal(err)
			}
			stage, err := stageCopy(bg, s.dir, dir, true)
			if err != nil {
				t.Fatal(err)
			}
			if err := copyFile(filepath.Join(made, databaseFile), filepath.Join(stage.dir, databaseFile)); err != nil {
				t.Fatal(err)
			}
			for _, name := range order[:cut] {
				if err := os.Rename(filepath.Join(stage.dir, name), filepath.Join(dir, name)); err != nil {
					t.Fatal(err)
				}
			}
			leaveFile(t, []byte("keep"), stage.dir, "notes.md")
			left := filesIn(t, stage.dir)

			if cut < len(order) {
				unpublished(t, dir)
				to := t.TempDir()
				if _, err := Restore(bg, dir, to, RestoreOptions{}); err == nil {
					t.Fatal("restored before the database was published")
				}
				unpublished(t, to)
			} else {
				restores(t, dir, "first", a, info.ID, want)
			}
			if cut > 0 {
				putBeside(t, other.dir, "first")
				changed := beside[min(cut, len(beside))-1]
				leaveFile(t, []byte("other "+changed), other.dir, changed)
				refuseBackupIdentityChange(t, other, dir)
			}
			if _, err := s.Backup(bg, dir, false); err != nil {
				t.Fatal("retry:", err)
			}
			checkBackupFiles(t, dir, left)
			restores(t, dir, "first", a, info.ID, want)
		})
	}
}

func TestBackupKeepsPublishedTLSFiles(t *testing.T) {
	plain, _, _ := owned(t, t.TempDir(), nil)
	defer plain.Close()
	secure, _, shared := owned(t, t.TempDir(), nil)
	defer secure.Close()
	leaveFile(t, []byte("same name"), plain.dir, "name")
	putBeside(t, secure.dir, "same")
	save(t, shared, "data", 0, send(t, shared, noise(100<<10)))
	for _, tc := range []struct {
		name        string
		first, next *Store
	}{
		{"invalid pair", plain, secure},
		{"removed", secure, plain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if _, err := tc.first.Backup(bg, dir, false); err != nil {
				t.Fatal(err)
			}
			if tc.name == "removed" {
				refuseBackupIdentityChange(t, tc.next, dir)
				return
			}
			before := filesIn(t, dir)
			if _, err := tc.next.Backup(bg, dir, false); err == nil || !strings.Contains(err.Error(), "matching private key") {
				t.Fatal("accepted an invalid pair or gave no repair guidance:", err)
			}
			if !maps.Equal(before, filesIn(t, dir)) {
				t.Fatal("refusing an invalid pair changed the earlier backup")
			}
		})
	}
}

// The server name is displayed to people. Joined computers remember the key.
func TestBackupLabelUpdateKeepsCredentials(t *testing.T) {
	s, _, dir := backupWithAssets(t)
	keys := map[string]fs.FileInfo{}
	for _, file := range []string{"tls.crt", "tls.key"} {
		name := filepath.Join(dir, file)
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		keys[name] = info
	}
	if got, err := s.Backup(bg, dir, false); err != nil || got.Blocks != 2 || got.Copied != 1 {
		t.Fatal("rename failed to keep existing blocks:", got, err)
	}
	hasServerFiles(t, dir, "later", "earlier")
	for name, before := range keys {
		if after, err := os.Stat(name); err != nil || !os.SameFile(before, after) {
			t.Fatal("a display name change replaced credentials:", err)
		}
	}
	for _, file := range []string{"tls.crt", "tls.key"} {
		leaveFile(t, []byte("changed "+file), s.dir, file)
		refuseBackupIdentityChange(t, s, dir)
		leaveFile(t, []byte("earlier "+file), s.dir, file)
	}
}

func TestBackupNeverMovesTheLiveLabelAside(t *testing.T) {
	s, _, dir := backupWithAssets(t)
	stage, err := stageCopy(bg, s.dir, dir, true)
	if err != nil {
		t.Fatal(err)
	}
	defer stage.discard()
	if err := copyFile(filepath.Join(dir, databaseFile), filepath.Join(stage.dir, databaseFile)); err != nil {
		t.Fatal(err)
	}
	// A directory cannot replace a regular file. It could take its place
	// only if publication moved the existing name out of the way first.
	src := filepath.Join(stage.dir, "name")
	if err := os.Rename(src, src+".saved"); err != nil {
		t.Fatal(err)
	}
	leaveFile(t, []byte("keep"), src, "notes")
	before := filesIn(t, dir)
	if err := stage.install(bg); err == nil {
		t.Fatal("the destination was emptied and a directory took the label's place")
	}
	if !maps.Equal(before, filesIn(t, dir)) {
		t.Fatal("the failed label replacement changed existing files")
	}
	hasBeside(t, dir, "earlier")
}

// Observe the real publication path and cancel between the label and database.
type stopAfterLabel struct {
	context.Context
	check func()
}

func (c stopAfterLabel) Err() error {
	c.check()
	return c.Context.Err()
}

func TestBackupCancelledDuringRename(t *testing.T) {
	s, _, dir := backupWithAssets(t)
	before := filesIn(t, dir)
	stage, err := stageCopy(bg, s.dir, dir, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(stage.files) != 1 {
		t.Fatal("unexpected number of files for a rename:", len(stage.files))
	}
	incoming, cut := t.TempDir(), t.TempDir()
	if _, err := s.Backup(bg, incoming, false); err != nil {
		t.Fatal(err)
	}
	if err := copyFile(filepath.Join(incoming, databaseFile), filepath.Join(stage.dir, databaseFile)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	stop := stopAfterLabel{ctx, func() {
		name, err := os.ReadFile(filepath.Join(dir, "name"))
		if err != nil {
			t.Fatal(err)
		}
		if string(name) == "later name" {
			hasServerFiles(t, dir, "later", "earlier")
			if err := os.CopyFS(cut, os.DirFS(dir)); err != nil {
				t.Fatal(err)
			}
			cancel()
		}
	}}
	if err := stage.install(stop); !errors.Is(err, context.Canceled) || ctx.Err() == nil {
		t.Fatal("did not cancel before the database rename:", err)
	}
	stage.discard()
	if !maps.Equal(before, filesIn(t, dir)) {
		t.Fatal("canceling did not leave the earlier backup intact")
	}
	// The copied state has no deferred rollback. The new label is already
	// visible, the earlier database and credentials still work, and a retry
	// can finish the interrupted copy.
	hasServerFiles(t, cut, "later", "earlier")
	if filesIn(t, cut)[filepath.Join(cut, databaseFile)] != before[filepath.Join(dir, databaseFile)] {
		t.Fatal("the earlier database was changed before publication")
	}
	recovered := t.TempDir()
	if lost, err := Restore(bg, cut, recovered, RestoreOptions{}); err != nil || lost != 0 {
		t.Fatal("restore of cut copy:", lost, err)
	}
	hasServerFiles(t, recovered, "later", "earlier")
	if got, err := s.Backup(bg, cut, false); err != nil || got.Copied != 1 || got.Blocks != 2 {
		t.Fatal("retry on cut copy:", got, err)
	}
	if got, err := s.Backup(bg, dir, false); err != nil || got.Copied != 1 {
		t.Fatal("retry:", got, err)
	}
	hasServerFiles(t, dir, "later", "earlier")
}

func TestBackupCancelsBetweenServerFiles(t *testing.T) {
	s, _, _ := owned(t, t.TempDir(), nil)
	defer s.Close()
	putBeside(t, s.dir, "first")
	made := t.TempDir()
	if _, err := s.Backup(bg, made, false); err != nil {
		t.Fatal(err)
	}
	for _, at := range []string{"tls.key", "tls.crt", "rollback blocked"} {
		t.Run(at, func(t *testing.T) {
			dir := t.TempDir()
			stage, err := stageCopy(bg, s.dir, dir, true)
			if err != nil {
				t.Fatal(err)
			}
			if err := copyFile(filepath.Join(made, databaseFile), filepath.Join(stage.dir, databaseFile)); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(bg)
			defer cancel()
			key, crt := filepath.Join(dir, "tls.key"), filepath.Join(dir, "tls.crt")
			stop := stopAfterLabel{ctx, func() {
				_, keyErr := os.Lstat(key)
				_, crtErr := os.Lstat(crt)
				if crtErr == nil && keyErr != nil {
					t.Fatal("certificate was published before its key")
				}
				if keyErr != nil || at != "tls.key" && crtErr != nil {
					return
				}
				if at == "rollback blocked" {
					// Simulate an independent change without exposing key data.
					when := time.Unix(1000000000, 0)
					if err := os.Chtimes(crt, when, when); err != nil {
						t.Fatal(err)
					}
				}
				cancel()
			}}
			err = stage.install(stop)
			stage.discard()
			if !errors.Is(err, context.Canceled) {
				t.Fatal("did not honor cancellation:", err)
			}
			unpublished(t, dir)
			if at == "rollback blocked" {
				if !strings.Contains(err.Error(), "changed again") || !strings.Contains(err.Error(), "kept") {
					t.Fatal("lost the rollback failure:", err)
				}
				for _, file := range []string{key, crt} {
					if _, err := os.Lstat(file); err != nil {
						t.Fatal("left an incomplete pair after rollback failed:", err)
					}
				}
			} else if len(filesIn(t, dir)) != 0 {
				t.Fatal("a canceled copy left server files")
			}
			if _, err := s.Backup(bg, dir, false); err != nil {
				t.Fatal("retry:", err)
			}
			hasBeside(t, dir, "first")
		})
	}
}
