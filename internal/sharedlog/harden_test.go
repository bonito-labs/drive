package sharedlog

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/remote"
)

// Another computer checks the storage at this moment, or died while it did.
func TestOpenDuringCheck(t *testing.T) {
	b := remote.NewMemory()
	must(t, b.Put(t.Context(), remote.Scratch[0]+"ABC", []byte("racer 1")))
	connect(t, b, Options{})
}

func TestCompactRemovesLeftovers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := remote.NewMemory()
		l := connect(t, b, Options{})
		left := func() (n int) {
			for _, dir := range remote.Scratch {
				n += len(names(t, b, dir))
			}
			return n
		}
		for _, dir := range remote.Scratch {
			must(t, b.Put(t.Context(), dir+"old", nil))
		}
		must(t, l.Compact(t.Context()))
		time.Sleep(wait - time.Minute)
		must(t, b.Put(t.Context(), remote.Scratch[1]+"young", []byte("x")))
		must(t, l.Compact(t.Context()))
		if left() != 3 {
			t.Error("an upload went that may be in use")
		}
		time.Sleep(time.Minute)
		must(t, l.Compact(t.Context()))
		if left() != 1 {
			t.Error(left(), "leftovers")
		}
	})
}

// Storage without any room has to get some from Compact, though it cannot take
// a new floor.
func TestCompactWhenFull(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := remote.NewMemory()
		l := connect(t, b, Options{})
		must(t, b.Put(t.Context(), chunk{1}.name(), []byte("nobody needs this")))
		must(t, l.Append(t.Context(), round(1, "a")))
		save(t, l, 1, 1)
		time.Sleep(31 * day)
		must(t, l.Append(t.Context(), round(2, "b")))
		save(t, l, 2, 2)
		b.Before = func(_ context.Context, call, _ string) error {
			if call == "create" {
				return remote.ErrFull
			}
			return nil
		}
		want(t, l.Compact(t.Context()), remote.ErrFull)
		if _, err := b.Size(t.Context(), chunk{1}.name()); err == nil {
			t.Error("the rubbish is still there")
		}
	})
}

// One small part named very often would fill the memory before anybody sees
// that its pages repeat.
func TestRepeatedPart(t *testing.T) {
	b := newCounted()
	l := connect(t, b, Options{})
	pages := make([]Page, 1000)
	for i := range pages {
		pages[i] = Page{uint32(i + 1), make([]byte, 4096)}
	}
	data := pack(pages)
	p := part{1, sha256.Sum256(data)}
	must(t, b.Put(t.Context(), p.name(), data))
	h := head{Round: round(1, "a"), id: l.id}
	for range 50 {
		h.parts = append(h.parts, p)
	}
	must(t, b.Put(t.Context(), logName(1), h.encode()))
	b.take()
	_, err := l.Read(t.Context(), 1)
	want(t, err, ErrDamaged)
	if calls := strings.Join(b.take(), "\n"); strings.Contains(calls, partsDir) {
		t.Error("it read the parts")
	}
}

// A computer dies at any request of Save and Compact, before or after it took
// effect. Whoever comes next finds everything, and in the end nothing is left over.
func TestDiesHalfway(t *testing.T) {
	died := errors.New("the computer died")
	for _, after := range []bool{false, true} {
		for last, done := 0, false; !done; last++ {
			synctest.Test(t, func(t *testing.T) {
				b := remote.NewMemory()
				l := connect(t, b, Options{})
				for seq := int64(1); seq <= 5; seq++ {
					must(t, l.Append(t.Context(), round(seq, fmt.Sprint(seq))))
				}
				save(t, l, 2, 1, 2, 3)
				time.Sleep(31 * day)
				save(t, l, 3, 1, 4, 5)
				must(t, l.Compact(t.Context()))
				time.Sleep(wait)

				var calls atomic.Int64
				die := func(context.Context, string, string) error {
					if calls.Add(1) > int64(last) {
						return died
					}
					return nil
				}
				if after {
					b.After = die
				} else {
					b.Before = die
				}
				s, file, _ := database(t, 5, 1, 4, 6)
				err := l.Save(t.Context(), s, file)
				if err == nil {
					err = l.Compact(t.Context())
				}
				done = err == nil
				b.Before, b.After = nil, nil

				n := connect(t, b, Options{})
				whole := func() {
					t.Helper()
					s, err := n.Latest(t.Context())
					must(t, err)
					file := filepath.Join(t.TempDir(), "new.db")
					must(t, n.Restore(t.Context(), s, file))
					for seq := s.Seq + 1; seq <= 5; seq++ {
						_, err := n.Read(t.Context(), seq)
						must(t, err)
					}
				}
				whole()
				save(t, n, 5, 1, 4, 6)
				for range 4 {
					must(t, n.Compact(t.Context()))
					time.Sleep(wait)
					whole()
				}
				if got := names(t, b, chunkDir); len(got) > 9 {
					t.Errorf("%d: %d chunks", last, len(got))
				}
				for _, name := range names(t, b, snapDir) {
					if strings.HasSuffix(name, draftEnd) {
						t.Errorf("%d: %s stays", last, name)
					}
				}
			})
			if t.Failed() {
				t.Fatalf("after %d requests, after=%v", last, after)
			}
		}
	}
}

// Restore that is stopped at any request leaves neither a file nor a part of one,
// and does not touch the one that was there.
func TestRestoreStops(t *testing.T) {
	b := remote.NewMemory()
	l := connect(t, b, Options{})
	save(t, l, 1, 1, 2, 3, 4, 5, 6)
	s, err := l.Latest(t.Context())
	must(t, err)
	for last := 0; ; last++ {
		ctx, cancel := context.WithCancel(t.Context())
		var calls atomic.Int64
		b.After = func(context.Context, string, string) error {
			if calls.Add(1) > int64(last) {
				cancel()
				return ctx.Err()
			}
			return nil
		}
		dir := t.TempDir()
		file := filepath.Join(dir, "bonito.db")
		must(t, os.WriteFile(file, []byte("old"), 0o600))
		err := l.Restore(ctx, s, file)
		cancel()
		b.After = nil
		if err == nil {
			return
		}
		want(t, err, context.Canceled)
		data, _ := os.ReadFile(file)
		if all, _ := os.ReadDir(dir); len(all) != 1 || string(data) != "old" {
			t.Fatalf("after %d requests: %v %q", last, all, data)
		}
	}
}
