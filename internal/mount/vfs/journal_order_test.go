package vfs

import (
	"bytes"
	"sync"
	"testing"

	"modernc.org/sqlite"
)

func TestFirstListingWritesEachJournalPageOnce(t *testing.T) {
	j, err := openJournal(t.TempDir(), &sync.Mutex{})
	if err != nil {
		t.Fatal(err)
	}
	defer j.close()
	rows := map[uint64][]byte{}
	for ino := range uint64(20_000) {
		rows[ino+1000] = bytes.Repeat([]byte("n"), 300)
	}
	written := func() (pages int) {
		t.Helper()
		conn, err := j.db.Conn(bg)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := conn.Raw(func(c any) (err error) {
			pages, _, err = c.(sqlite.DBStatus).Status(sqlite.DBStatusCacheWrite, true)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return pages
	}
	written()
	if err := j.write(rows, map[string]string{}, nil, false); err != nil {
		t.Fatal(err)
	}
	wrote := written()
	var pages int
	if err := j.db.QueryRow(`PRAGMA page_count`).Scan(&pages); err != nil {
		t.Fatal(err)
	}
	if wrote > pages*5/4 {
		t.Errorf("wrote %d pages for a journal of %d", wrote, pages)
	}
}
