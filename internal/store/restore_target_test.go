package store

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

type backedUp struct {
	s      *Store
	a      *Account
	d      api.Drive
	big    []byte
	file   api.Entry
	block  string
	folder string
}

func backUp(t *testing.T) *backedUp {
	t.Helper()
	b := &backedUp{big: noise(300 << 10), folder: filepath.Join(t.TempDir(), "backup")}
	b.s, b.a, b.d = owned(t, t.TempDir(), nil)
	t.Cleanup(func() { b.s.Close() })
	content := send(t, b.d, b.big)
	b.block = content.Blocks[0]
	b.file = save(t, b.d, "big.bin", 0, content)
	for i := range 60 {
		save(t, b.d, fmt.Sprintf("%02d-%s", i, strings.Repeat("n", 200)), 0, text("small"))
	}
	if _, err := b.s.Backup(bg, b.folder, false); err != nil {
		t.Fatal(err)
	}
	return b
}

func (b *backedUp) blockFile(folder string) string {
	return (&Disk{dir: filepath.Join(folder, "blocks")}).file(b.block)
}

// restored checks that a folder has what the backup has.
func (b *backedUp) restored(t *testing.T, to string) {
	t.Helper()
	r := open(t, to)
	defer r.Close()
	if got, err := r.Verify(bg, true); err != nil || len(got.Problems) > 0 {
		t.Fatalf("%d problems, %.1q %v", len(got.Problems), got.Problems, err)
	}
	info, err := b.d.Info(bg)
	if err != nil {
		t.Fatal(err)
	}
	back, err := (&Account{s: r, token: b.a.token}).Open(bg, info.ID)
	if err != nil {
		t.Fatal(err)
	}
	reads(t, back, b.file.ID, 0, b.big)
	if _, err := back.Stat(bg, "later.txt"); api.CodeOf(err) != api.CodeNotFound {
		t.Fatal("more than the backup had:", err)
	}
}

func noDatabase(t *testing.T, to string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(to, databaseFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("a restore that failed left a database:", err)
	}
}

// Someone whose database was damaged deletes only that and restores.
func TestRestoreBesideAnOldLog(t *testing.T) {
	b := backUp(t)
	save(t, b.d, "later.txt", 0, text("after the backup"))
	to := t.TempDir()
	for _, end := range []string{"-wal", "-shm"} {
		data, err := os.ReadFile(filepath.Join(b.s.dir, databaseFile+end))
		if err == nil {
			err = os.WriteFile(filepath.Join(to, databaseFile+end), data, 0o600)
		}
		if err != nil && (end == "-wal" || runtime.GOOS != "windows") { // Windows locks the other one
			t.Fatal(err)
		}
	}
	before := filesIn(t, to)
	if lost, err := Restore(bg, b.folder, to, RestoreOptions{Damaged: true}); err == nil || lost != 0 || !strings.Contains(err.Error(), "-wal") {
		t.Fatal("restored beside an old log:", lost, err)
	}
	noDatabase(t, to)
	checkBackupFiles(t, to, before)
	saved := t.TempDir()
	for file := range before {
		if err := os.Rename(file, filepath.Join(saved, filepath.Base(file))); err != nil {
			t.Fatal(err)
		}
	}
	if lost, err := Restore(bg, b.folder, to, RestoreOptions{}); err != nil || lost != 0 {
		t.Fatal(lost, err)
	}
	b.restored(t, to)
}

func TestRestoreOverADamagedBlock(t *testing.T) {
	b := backUp(t)
	to := t.TempDir()
	name := b.blockFile(to)
	rotten := append([]byte("rot"), b.big[3:]...)
	if err := errors.Join(os.MkdirAll(filepath.Dir(name), 0o700), os.WriteFile(name, rotten, 0o600)); err != nil {
		t.Fatal(err)
	}
	if lost, err := Restore(bg, b.folder, to, RestoreOptions{}); err != nil || lost != 0 {
		t.Fatal(lost, err)
	}
	b.restored(t, to)
}

func TestFailedRestoreKeepsWhatWasThere(t *testing.T) {
	b := backUp(t)
	if err := os.WriteFile(filepath.Join(b.folder, "tls.key"), []byte("from the backup"), 0o600); err != nil {
		t.Fatal(err)
	}
	block, err := os.ReadFile(b.blockFile(b.folder))
	if err != nil || !bytes.Equal(block, b.big) {
		t.Fatal("this block is not the file:", err)
	}
	if err := os.Remove(b.blockFile(b.folder)); err != nil {
		t.Fatal(err)
	}
	fill := func(names ...string) string {
		dir := t.TempDir()
		for _, name := range names {
			file := filepath.Join(dir, filepath.FromSlash(name))
			if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, []byte("mine: "+name), 0o600)); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}

	taken := fill(databaseFile, databaseFile+"-wal", databaseFile+"-shm", "lock", "tls.key", "name", "blocks/ab/cd")
	before := filesIn(t, taken)
	if _, err := Restore(bg, b.folder, taken, RestoreOptions{Damaged: true}); err == nil || !strings.Contains(err.Error(), "has data already") {
		t.Fatal(err)
	}
	if after := filesIn(t, taken); !maps.Equal(before, after) {
		t.Fatal("a refused restore changed the folder")
	}

	left := fill("blocks/ab/cd", "index/x", "thesis.doc", "photos/one.jpg", "backup.new/notes",
		"beside.new/tls.key.1", ".bonito-copy-123/name", "bucket.new", databaseFile+".news",
		databaseFile+".new", databaseFile+".new.123", databaseFile+".new-wal.456")
	before = filesIn(t, left)
	if lost, err := Restore(bg, b.folder, left, RestoreOptions{}); err == nil || lost != 1 {
		t.Fatal(lost, err)
	}
	noDatabase(t, left)
	checkBackupFiles(t, left, before)
	if err := os.WriteFile(b.blockFile(b.folder), block, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(bg, b.folder, left, RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	checkBackupFiles(t, left, before)
	if err := removeAll(filepath.Join(left, "index", "x"), filepath.Join(left, "index")); err != nil {
		t.Fatal(err)
	}
	b.restored(t, left)
}

func TestRestoreRefusesExistingServerFiles(t *testing.T) {
	b := backUp(t)
	putBeside(t, b.folder, "incoming")
	for _, file := range []string{"name", "tls.crt", "tls.key", databaseFile + "-shm", databaseFile + "-journal"} {
		t.Run(file, func(t *testing.T) {
			to := t.TempDir()
			leaveFile(t, nil, to, "lock")
			leaveFile(t, []byte("keep"), to, file)
			before := filesIn(t, to)
			if _, err := Restore(bg, b.folder, to, RestoreOptions{}); err == nil || !strings.Contains(err.Error(), file) {
				t.Fatal("restored over", file, err)
			}
			if !maps.Equal(before, filesIn(t, to)) {
				t.Fatal("changed files despite refusing the destination")
			}
		})
	}
}

func TestRestoreRetriesInterruptedPublication(t *testing.T) {
	b := backUp(t)
	putBeside(t, b.folder, "incoming")
	to := t.TempDir()
	stage, err := stageCopy(bg, b.folder, to, false)
	if err != nil {
		t.Fatal(err)
	}
	// Leave the private directory and the first published file in place.
	if err := copyFile(filepath.Join(b.folder, databaseFile), filepath.Join(stage.dir, databaseFile)); err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(to, "name")
	if err := os.Rename(filepath.Join(stage.dir, "name"), first); err != nil {
		t.Fatal(err)
	}
	leaveFile(t, b.big, b.blockFile(to))
	before := filesIn(t, to)
	original, err := os.Stat(first)
	if err != nil {
		t.Fatal(err)
	}
	if lost, err := Restore(bg, b.folder, to, RestoreOptions{}); err != nil || lost != 0 {
		t.Fatal(lost, err)
	}
	if now, err := os.Stat(first); err != nil || !os.SameFile(original, now) {
		t.Fatal("replaced an identical file", err)
	}
	checkBackupFiles(t, to, before)
	hasBeside(t, to, "incoming")
	b.restored(t, to)
}
