package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFailedStartReleasesDatabase(t *testing.T) {
	dir := t.TempDir()
	blocks := filepath.Join(dir, "blocks")
	// Fail after migration, before the writer starts.
	if err := os.WriteFile(blocks, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, attached := range []bool{false, true} {
		s := newStore(dir, Options{})
		err := s.start(attached)
		if err == nil {
			s.Close()
			t.Fatal("started with a file in place of the blocks folder")
		}
		if err := s.release(); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(err.Error(), blocks) {
			t.Fatal(err)
		}
		if n := s.db.Stats().InUse; n != 0 {
			t.Errorf("connections in use after failed start (attached=%t) = %d, want 0", attached, n)
		}
	}
	if err := os.Remove(blocks); err != nil {
		t.Fatal(err)
	}
	if err := open(t, dir).Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, databaseFile)); err != nil {
		t.Fatal(err)
	}
}

func TestStoreConnectionSettings(t *testing.T) {
	dir := t.TempDir()
	check := func(s *Store, vacuum string) {
		t.Helper()
		defer s.Close()
		sync := "2" // FULL
		if noSync {
			sync = "0"
		}
		settings := func(q *conn) error {
			for name, want := range map[string]string{
				"journal_mode": "wal", "auto_vacuum": vacuum, "synchronous": sync,
				"fullfsync": "1", "checkpoint_fullfsync": "1",
			} {
				var got string
				if _, err := q.get("PRAGMA "+name, nil, &got); err != nil {
					return err
				}
				if got != want {
					t.Errorf("%s = %s, want %s", name, got, want)
				}
			}
			return nil
		}
		if err := s.write(bg, func(tx *txn) error { return settings(tx.conn) }); err != nil {
			t.Fatal("writer:", err)
		}
		if err := s.read(bg, settings); err != nil {
			t.Fatal("reader:", err)
		}
		if err := s.apart(settings); err != nil {
			t.Fatal("independent reader:", err)
		}
	}
	check(open(t, dir), "2") // New databases use incremental vacuum.
	// Opening an existing database must leave its vacuum policy alone.
	if err := onDatabase(bg, databaseURL(filepath.Join(dir, databaseFile)), func(q *conn) error {
		return q.exec("PRAGMA auto_vacuum = FULL")
	}); err != nil {
		t.Fatal(err)
	}
	check(open(t, dir), "1")
}
