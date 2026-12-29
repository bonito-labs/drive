package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// SQLite says the same when a limit on its pages is reached as on a full disk.
func TestWritesUseTheReserveOnAFullDisk(t *testing.T) {
	s, _, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	save(t, d, "a.txt", 0, &api.Content{Size: 1, Inline: []byte("x")})
	limit := func(pages int) {
		t.Helper()
		if err := s.write(bg, func(q *txn) error {
			var now int
			_, err := q.get(`PRAGMA page_count`, nil, &now)
			q.get(fmt.Sprintf(`PRAGMA max_page_count = %d`, now+pages), nil, &now)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	mkdir := func() error {
		return commitOps(d, api.Op{Kind: api.OpMkdir, Path: api.NewKey()})
	}
	for i := range reserveFiles {
		if err := errors.Join(os.MkdirAll(filepath.Join(s.dir, reserveFolder), 0o700), os.WriteFile(reserveName(s.dir, i), []byte("x"), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	limit(0)
	var err error
	for range 1000 {
		if err = mkdir(); err != nil {
			break
		}
	}
	if api.CodeOf(err) != api.CodeFull || !isDiskFull(err) {
		t.Fatal("a full disk said:", err)
	}
	if left, err := os.ReadDir(filepath.Join(s.dir, reserveFolder)); err != nil || len(left) > 0 {
		t.Fatal("the reserve was not used:", left, err)
	}
	if _, err := d.Stat(bg, "a.txt"); err != nil {
		t.Fatal("nothing can be read:", err)
	}
	limit(1000)
	if err := mkdir(); err != nil {
		t.Fatal("still full with room again:", err)
	}
}

type stuck struct{ Blobs }

func (stuck) Delete(context.Context, string) error { return errors.New("stuck") }

// What a purge asked for has to outlast a full disk.
func TestFreeingIsAskedForUntilItWorks(t *testing.T) {
	s, _, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	send(t, d, noise(100<<10))
	if err := s.write(bg, func(q *txn) error {
		return errors.Join(q.exec(`DELETE FROM uploads`), q.exec(`INSERT INTO meta (key, value) VALUES (?, 1)`, freeing))
	}); err != nil {
		t.Fatal(err)
	}
	disk := s.blobs
	s.blobs = stuck{disk}
	if _, err := s.freeWhenAsked(bg); err == nil {
		t.Fatal("no error")
	}
	s.blobs = disk
	if err := s.read(bg, func(q *conn) error {
		var value int
		if ok, err := q.get(`SELECT value FROM meta WHERE key = ?`, []any{freeing}, &value); err != nil || !ok {
			t.Error("the wish is gone:", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
