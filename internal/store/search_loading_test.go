//go:build unix

package store

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// A segment that takes long to read holds up searches and nothing else.
func TestDriveAnswersWhileSearchIndexLoads(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	made, err := s.Setup(t.Context(), "Ada", "laptop")
	must(t, err)
	a, err := s.Account(made.Secret, "")
	must(t, err)
	info, err := a.CreateDrive(t.Context(), "Work")
	must(t, err)
	d, err := a.Open(t.Context(), info.ID)
	must(t, err)
	must(t, commitOps(d, note("a"), note("b")))
	must(t, s.Close())
	// Opening a pipe waits for its other end.
	pipe := filepath.Join(dir, "index", "00000000ffffffff.seg")
	must(t, syscall.Mkfifo(pipe, 0o600))
	finish := sync.OnceFunc(func() {
		end, err := os.OpenFile(pipe, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		for deadline := time.Now().Add(10 * time.Second); err != nil && time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			end, err = os.OpenFile(pipe, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		}
		if err != nil {
			t.Error(err)
			return
		}
		end.Close()
	})

	opened := make(chan *Store, 1)
	go func() {
		s, err := Open(dir, Options{})
		if err != nil {
			t.Error(err)
		}
		opened <- s
	}()
	select {
	case s = <-opened:
	case <-time.After(10 * time.Second):
		finish()
		t.Fatal("the store waited for the search index")
	}
	defer s.Close()
	defer finish()
	a, err = s.Account(made.Secret, "")
	must(t, err)
	d, err = a.Open(t.Context(), info.ID)
	must(t, err)
	apply(t, d, note("c"))
	old, err := d.Stat(t.Context(), "a")
	must(t, err)
	apply(t, d, api.Op{Kind: api.OpDelete, ID: old.ID, Base: old.Rev})
	pages := make(chan api.GrepPage, 1)
	go func() {
		page, err := d.Grep(context.Background(), api.GrepOptions{Pattern: "x"})
		if err != nil {
			t.Error(err)
		}
		pages <- page
	}()
	time.Sleep(20 * time.Millisecond)
	if len(pages) != 0 {
		t.Error("a grep did not wait")
	}
	apply(t, d, note("d"))
	finish()
	page := <-pages
	var paths string
	for _, m := range page.Matches {
		paths += m.Path
	}
	if !page.Complete || paths != "bcd" {
		t.Errorf("%q in %+v", paths, page)
	}
}
