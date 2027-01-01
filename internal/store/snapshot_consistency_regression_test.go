package store

import (
	"errors"
	"testing"
)

func TestSharedRawPageRequiresCompletePage(t *testing.T) {
	check(t, onDatabase(bg, ":memory:", func(q *conn) error {
		check(t, q.exec("CREATE TABLE test (n INTEGER)"))
		is, err := q.shape()
		check(t, err)
		if _, err := q.rawPage(is.pages+1, is.pageSize); err == nil {
			t.Error("missing page returned as data")
		}
		if _, err := q.rawPage(1, is.pageSize*2); err == nil {
			t.Error("wrong-sized page returned as data")
		}
		return nil
	}))
}

func TestSharedMisfitDuringSnapshot(t *testing.T) {
	b := newBucket()
	var duringDump func() error // protected by sh.saving
	s, err := openEnd(t.TempDir(), b.line(), func(step string) error {
		if step == "dumped" && duringDump != nil {
			return duringDump()
		}
		return nil
	})
	check(t, err)
	defer s.Close()
	s.sh.saving.Lock()
	defer s.sh.saving.Unlock()
	defer func() { duringDump = nil }()
	duringDump = func() error {
		return s.call(bg, func() error {
			s.breaks(errors.New("test"))
			return nil
		})
	}
	before := b.saves
	check(t, s.snapshot(bg))
	if s.Shared().Problem == "" || b.saves != before {
		t.Fatal("snapshot published despite a mismatch during the dump", s.Shared(), before, b.saves)
	}
}
