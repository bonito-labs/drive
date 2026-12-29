package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func backupWithAssets(t *testing.T) (*Store, api.Drive, string) {
	t.Helper()
	s, _, d := owned(t, t.TempDir(), nil)
	t.Cleanup(func() { s.Close() })
	dir := filepath.Join(t.TempDir(), "backup")
	putBeside(t, s.dir, "earlier")
	save(t, d, "first.bin", 0, send(t, d, noise(100<<10)))
	if got, err := s.Backup(bg, dir, false); err != nil || got.Copied != 1 {
		t.Fatalf("first backup: %+v, %v", got, err)
	}
	hasBeside(t, dir, "earlier")
	leaveFile(t, []byte("later name"), s.dir, "name")
	save(t, d, "second.bin", 0, send(t, d, noise(100<<10)))
	return s, d, dir
}

func filesIn(t *testing.T, dir string) map[string][32]byte {
	t.Helper()
	all := map[string][32]byte{}
	if err := filepath.WalkDir(dir, func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(name)
		all[name] = sha256.Sum256(data)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return all
}

func checkBackupFiles(t *testing.T, dir string, before map[string][32]byte) {
	t.Helper()
	after := filesIn(t, dir)
	for name, sum := range before {
		if after[name] != sum {
			t.Errorf("backup changed or removed %s", name)
		}
	}
}

func TestBackupKeepsUnrelatedStagingFolders(t *testing.T) {
	for _, name := range []string{"beside.new", "backup.new"} {
		t.Run(name, func(t *testing.T) {
			s, _, dir := backupWithAssets(t)
			other := filepath.Join(dir, name)
			leaveFile(t, []byte("notes"), other, "project", "notes.md")
			leaveFile(t, []byte("keep"), other, "tls.key.1")
			mine := filesIn(t, other)
			for _, file := range []string{databaseFile + ".new", databaseFile + ".new-shm", databaseFile + ".news", "blocks/tmp/keep"} {
				path := filepath.Join(dir, file)
				leaveFile(t, []byte(file), path)
				mine[path] = sha256.Sum256([]byte(file))
			}
			if _, err := s.Backup(bg, dir, false); err != nil {
				t.Fatal(err)
			}
			hasServerFiles(t, dir, "later", "earlier")
			checkBackupFiles(t, dir, mine)
		})
	}
}

func TestBackupRefusesAmbiguousFiles(t *testing.T) {
	s, _, _ := owned(t, t.TempDir(), nil)
	defer s.Close()
	putBeside(t, s.dir, "incoming")
	for _, file := range []string{databaseFile, databaseFile + "-wal", databaseFile + "-shm", databaseFile + "-journal", "name", "tls.crt", "tls.key"} {
		t.Run(file, func(t *testing.T) {
			dir := t.TempDir()
			leaveFile(t, nil, dir, "lock")
			leaveFile(t, []byte("keep"), dir, file)
			leaveFile(t, []byte("keep"), dir, "blocks", "tmp", "notes")
			before := filesIn(t, dir)
			if _, err := s.Backup(bg, dir, false); err == nil || !strings.Contains(err.Error(), file) {
				t.Fatal("did not refuse", file, err)
			}
			if !maps.Equal(before, filesIn(t, dir)) {
				t.Fatal("changed the destination on refusal")
			}
		})
	}
}

func TestBackupRollsBackServerFiles(t *testing.T) {
	s, _, prior := backupWithAssets(t)
	dir := t.TempDir()
	leaveFile(t, []byte("keep"), dir, "notes.md")
	before := filesIn(t, dir)
	stage, err := stageCopy(bg, s.dir, dir, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := copyFile(filepath.Join(prior, databaseFile), filepath.Join(stage.dir, databaseFile)); err != nil {
		t.Fatal(err)
	}
	// Fail the last sidecar rename after two files have been published.
	if err := os.Remove(filepath.Join(stage.dir, beside[len(beside)-1])); err != nil {
		t.Fatal(err)
	}
	if err := stage.install(bg); err == nil {
		t.Fatal("unexpectedly installed a partial set of files")
	}
	stage.discard()
	if !maps.Equal(before, filesIn(t, dir)) {
		t.Fatal("failed to restore the earlier server files")
	}
}

func TestBackupBlockReplacement(t *testing.T) {
	d, err := NewDisk(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	good, bad := []byte("good"), []byte("oops")
	hash := api.HashBlock(good)
	check := func(want []byte) {
		t.Helper()
		if got, err := os.ReadFile(d.file(hash)); err != nil || string(got) != string(want) {
			t.Fatalf("block %q, want %q, %v", got, want, err)
		}
	}
	if err := d.Put(bg, hash, good); err != nil {
		t.Fatal(err)
	}
	leaveFile(t, bad, d.file(hash))
	if err := d.Put(bg, hash, good); err != nil {
		t.Fatal(err)
	}
	check(bad) // Put reuses same-sized blocks by default.
	tmp := filepath.Join(d.dir, "tmp")
	if err := os.Remove(tmp); err != nil {
		t.Fatal(err)
	}
	if err := d.replace(hash, good); err == nil {
		t.Fatal("wrote a block without a staging folder")
	}
	check(bad)
	if err := os.Mkdir(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := d.replace(hash, good); err != nil {
		t.Fatal(err)
	}
	check(good)
	d.early = true
	leaveFile(t, bad, d.file(hash))
	if err := d.Put(bg, hash, good); err != nil {
		t.Fatal(err)
	}
	check(good)
}

func TestBackupKeepsAssetsWhenKeyIsBlocked(t *testing.T) {
	s, _, dir := backupWithAssets(t)
	key := filepath.Join(dir, "tls.key")
	if err := os.Rename(key, filepath.Join(dir, "saved.key")); err != nil {
		t.Fatal(err)
	}
	leaveFile(t, []byte("keep"), key, "notes.md")
	before := filesIn(t, dir)
	if _, err := s.Backup(bg, dir, false); err == nil {
		t.Fatal("replaced a backup despite the blocked key")
	}
	checkBackupFiles(t, dir, before)
}

func TestBackupAssetsAfterCancellation(t *testing.T) {
	s, d, dir := backupWithAssets(t)
	before := filesIn(t, dir)
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	disk := s.blobs
	s.blobs = &brokenBlobs{Blobs: disk, stop: func(int64) error {
		cancel()
		return ctx.Err()
	}}
	_, err := s.Backup(ctx, dir, false)
	s.blobs = disk
	if err == nil || ctx.Err() == nil {
		t.Fatalf("expected cancellation while copying the new block, got %v", err)
	}
	checkBackupFiles(t, dir, before)

	if got, err := s.Backup(bg, dir, false); err != nil || got.Blocks != 2 || got.Copied != 1 {
		t.Fatalf("retry: %+v, %v", got, err)
	}
	hasServerFiles(t, dir, "later", "earlier")
	save(t, d, "third.bin", 0, send(t, d, noise(100<<10)))
	if got, err := s.Backup(bg, dir, false); err != nil || got.Blocks != 3 || got.Copied != 1 {
		t.Fatalf("incremental backup: %+v, %v", got, err)
	}
	hasServerFiles(t, dir, "later", "earlier")
}

func TestBackupRechecksDestination(t *testing.T) {
	s, _, dir := backupWithAssets(t)
	before := filesIn(t, dir)
	wal := filepath.Join(dir, databaseFile+"-wal")
	disk := s.blobs
	s.blobs = &brokenBlobs{Blobs: disk, stop: func(int64) error {
		return os.WriteFile(wal, []byte("keep this log"), 0o600)
	}}
	_, err := s.Backup(bg, dir, false)
	s.blobs = disk
	if err == nil || !strings.Contains(err.Error(), "-wal") {
		t.Fatal("installed a new database beside a log that appeared during the copy", err)
	}
	before[wal] = sha256.Sum256([]byte("keep this log"))
	checkBackupFiles(t, dir, before)
}

func TestBackupRetriesAnInterruptedCopy(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	putBeside(t, s.dir, "only")
	info, _ := d.Info(bg)
	data := noise(100 << 10)
	file := save(t, d, "one", 0, send(t, d, data))
	dir, interrupted := t.TempDir(), t.TempDir()
	leaveFile(t, nil, interrupted, "lock")
	disk := s.blobs
	s.blobs = &brokenBlobs{Blobs: disk, stop: func(int64) error {
		// Snapshot the actual on-disk state while the copy is in progress.
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if entry.IsDir() {
				if err := os.CopyFS(filepath.Join(interrupted, entry.Name()), os.DirFS(filepath.Join(dir, entry.Name()))); err != nil {
					return err
				}
			}
		}
		return context.Canceled
	}}
	_, err := s.Backup(bg, dir, false)
	s.blobs = disk
	if !errors.Is(err, context.Canceled) {
		t.Fatal("the copy was not interrupted at a block read", err)
	}
	before := filesIn(t, interrupted)
	if len(before) < 5 {
		t.Fatal("missing the staged database or server files")
	}
	if _, err := s.Backup(bg, interrupted, false); err != nil {
		t.Fatal(err)
	}
	checkBackupFiles(t, interrupted, before)
	restores(t, interrupted, "only", a, info.ID, map[string][]byte{file.ID: data})
}
