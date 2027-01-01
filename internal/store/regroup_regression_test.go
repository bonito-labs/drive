package store

import (
	"context"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestSharedOversizedRegroup(t *testing.T) {
	g := newTeam(t, 1)
	s, err := Open(t.TempDir(), Options{Shared: &roundLimit{g.b.line(), 1 << 20}, Log: quiet()})
	check(t, err)
	defer s.Close()

	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	var saved int
	small := &job{ctx: bg, done: make(chan struct{}), run: func(x *txn) error {
		x.onCommit(func() { saved++; cancel() })
		return x.exec("INSERT INTO meta (key, value) VALUES ('small', 1)")
	}}
	large := &job{ctx: bg, done: make(chan struct{}), run: func(x *txn) error {
		return x.exec("INSERT INTO meta (key, value) VALUES ('large', randomblob(2000000))")
	}}
	canceled := &job{ctx: ctx, done: make(chan struct{}), run: func(x *txn) error {
		return x.exec("INSERT INTO meta (key, value) VALUES ('canceled', 1)")
	}}
	// Start with all jobs in the batch regardless of how long opening takes.
	check(t, s.call(bg, func() error {
		s.turnJobs([]*job{small, canceled, large}, maxBatch)
		return nil
	}))
	<-small.done
	<-large.done
	<-canceled.done
	if canceled.err != context.Canceled || count2(t, s, "meta WHERE key = 'canceled'") != 0 {
		t.Fatalf("retry after cancellation returned %v", canceled.err)
	}
	if small.again || large.again {
		t.Fatal("the same oversized group can be queued again")
	}
	check(t, small.err)
	if saved != 1 || api.CodeOf(large.err) != api.CodeInvalid {
		t.Fatalf("small committed %d times, large returned %v", saved, large.err)
	}
	if n := count2(t, s, "meta WHERE key = 'large'"); n != 0 {
		t.Fatal("oversized write persisted")
	}
}

func TestSharedOversizedRegroupDuringClose(t *testing.T) {
	g := newTeam(t, 1)
	s, err := Open(t.TempDir(), Options{Shared: &roundLimit{g.b.line(), 1 << 20}, Log: quiet()})
	check(t, err)
	defer s.Close()

	small := &job{ctx: bg, done: make(chan struct{}), run: func(x *txn) error {
		x.onCommit(func() {
			go s.Close()
			<-s.closing
		})
		return x.exec("INSERT INTO meta (key, value) VALUES ('small', 1)")
	}}
	large := &job{ctx: bg, done: make(chan struct{}), run: func(x *txn) error {
		return x.exec("INSERT INTO meta (key, value) VALUES ('large', randomblob(2000000))")
	}}
	check(t, s.call(bg, func() error {
		s.turnJobs([]*job{small, large}, maxBatch)
		return nil
	}))
	<-small.done
	<-large.done
	check(t, small.err)
	if api.CodeOf(large.err) != api.CodeUnavailable {
		t.Fatalf("retry during shutdown returned %v", large.err)
	}
}
