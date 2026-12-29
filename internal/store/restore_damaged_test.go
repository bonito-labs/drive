package store

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestRestoreOfADamagedDatabase(t *testing.T) {
	b := backUp(t)
	name := filepath.Join(b.folder, databaseFile)
	whole, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	var size, page int
	if err := onDatabase(bg, databaseURL(name), func(q *conn) error {
		_, err := q.get(`PRAGMA page_size`, nil, &size)
		_, err2 := q.get(`SELECT MAX(pageno) FROM dbstat WHERE name = 'changes'`, nil, &page)
		return errors.Join(err, err2)
	}); err != nil || page < 2 {
		t.Fatal(page, err)
	}
	torn := slices.Clone(whole)
	copy(torn[(page-1)*size:], noise(size))
	for _, c := range []struct {
		name string
		data []byte
		more bool // --damaged can go on
	}{{"empty", nil, false}, {"cut short", whole[:len(whole)/2], false}, {"something else", noise(64 << 10), false}, {"a page nobody reads", torn, true}} {
		t.Run(c.name, func(t *testing.T) {
			if err := os.WriteFile(name, c.data, 0o600); err != nil {
				t.Fatal(err)
			}
			to := t.TempDir()
			lost, err := Restore(bg, b.folder, to, RestoreOptions{})
			if err == nil || lost != 0 || !strings.Contains(err.Error(), "database in this backup is damaged") || strings.Contains(err.Error(), "--damaged") != c.more {
				t.Fatal(lost, err)
			}
			noDatabase(t, to)
			if _, err := Restore(bg, b.folder, to, RestoreOptions{Damaged: true}); (err == nil) != c.more {
				t.Fatal("with --damaged:", err)
			}
			if c.more {
				return
			}
			if err := os.WriteFile(name, whole, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Restore(bg, b.folder, to, RestoreOptions{}); err != nil {
				t.Fatal("a good backup into the same folder:", err)
			}
			b.restored(t, to)
		})
	}
}

func TestRestoreOfANewerBackup(t *testing.T) {
	b := backUp(t)
	now := migrations
	defer func() { migrations = now }()
	migrations = append(slices.Clone(now), `CREATE TABLE extra (a TEXT)`)
	open(t, b.folder).Close()
	migrations = now
	to := t.TempDir()
	for _, damaged := range []bool{false, true} {
		if _, err := Restore(bg, b.folder, to, RestoreOptions{Damaged: damaged}); err == nil || !strings.Contains(err.Error(), "newer Bonito") {
			t.Fatal(err)
		}
		noDatabase(t, to)
	}
	migrations = append(slices.Clone(now), `CREATE TABLE extra (a TEXT)`)
	if _, err := Restore(bg, b.folder, to, RestoreOptions{}); err != nil {
		t.Fatal("after an update:", err)
	}
	b.restored(t, to)
}

func TestRestoreWithoutPermission(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("file modes stop nobody here")
	}
	b := backUp(t)
	for _, c := range []struct {
		name string
		mode fs.FileMode
	}{{b.folder, 0o700}, {b.blockFile(b.folder), 0o600}} {
		if err := os.Chmod(c.name, 0); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(c.name, 0o700)
		to := t.TempDir()
		for _, damaged := range []bool{false, true} { // a block that can still be had is not lost
			if lost, err := Restore(bg, b.folder, to, RestoreOptions{Damaged: damaged}); !errors.Is(err, fs.ErrPermission) || lost != 0 {
				t.Errorf("%s: %d %v", c.name, lost, err)
			}
			noDatabase(t, to)
		}
		if c.name == b.folder {
			if _, err := BackupTime(b.folder); !errors.Is(err, fs.ErrPermission) {
				t.Error(err)
			}
		}
		if err := os.Chmod(c.name, c.mode); err != nil {
			t.Fatal(err)
		}
		if _, err := Restore(bg, b.folder, to, RestoreOptions{}); err != nil {
			t.Fatal(err)
		}
		b.restored(t, to)
	}
}
