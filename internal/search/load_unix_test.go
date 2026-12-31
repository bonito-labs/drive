//go:build unix

package search_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/search"
)

// openLoading opens an index that goes on loading until finish, as opening a
// pipe waits for its other end. The pipe is then a damaged segment.
func openLoading(t *testing.T, dir string) (x *search.Index, pipe string, finish func()) {
	t.Helper()
	pipe = filepath.Join(dir, "00000000ffffffff.seg")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	finished := false
	finish = func() {
		for deadline := time.Now().Add(10 * time.Second); !finished; time.Sleep(time.Millisecond) {
			if end, err := os.OpenFile(pipe, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
				end.Close()
				finished = true
			} else if time.Now().After(deadline) {
				t.Error("nothing opened the segment")
				return
			}
		}
	}
	opened := make(chan *search.Index, 1)
	go func() {
		x, err := search.OpenWith(dir, search.Limits{Docs: 40, Text: 1 << 20, Segments: 8, Idle: 3600, WarmFiles: 1000, WarmBytes: 1 << 30})
		if err != nil {
			t.Error(err)
		}
		opened <- x
	}()
	select {
	case x = <-opened:
	case <-time.After(10 * time.Second):
		finish()
		t.Fatal("opening the index waited for its segments")
	}
	t.Cleanup(func() {
		finish()
		x.Close()
	})
	return x, pipe, finish
}

func TestSearchesWaitForLoading(t *testing.T) {
	dir := t.TempDir()
	src := numbered(100)
	x := openSmall(t, dir, search.Limits{Text: 1 << 20})
	addAll(t, x, src)
	x.Close()
	half := filepath.Join(dir, "0000000000000007.seg.tmp")
	write(t, half, []byte("half"))

	x, pipe, finish := openLoading(t, dir)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := x.Grep(ctx, src, api.GrepOptions{Pattern: "unique00042mark"}); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled grep: %v", err)
	}
	if _, err := x.Search(ctx, src, api.SearchOptions{Query: "unique00042mark"}); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled search: %v", err)
	}
	if n, err := x.Add(ctx, src, src.Files(ctx, "", "")); n != 0 || !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled add: %d, %v", n, err)
	}
	if _, err := x.Grep(t.Context(), src, api.GrepOptions{Pattern: "("}); api.CodeOf(err) != api.CodeInvalid {
		t.Errorf("a wrong pattern: %v", err)
	}

	src.put("g", "unique00042mark came while loading\n")
	src.reads.Store(0)
	greps, hits := make(chan api.GrepPage, 1), make(chan api.SearchPage, 1)
	go func() {
		page, err := x.Grep(context.Background(), src, api.GrepOptions{Pattern: "unique00042mark"})
		if err != nil {
			t.Error(err)
		}
		greps <- page
	}()
	go func() {
		page, err := x.Search(context.Background(), src, api.SearchOptions{Query: "unique00042mark"})
		if err != nil {
			t.Error(err)
		}
		hits <- page
	}()
	time.Sleep(900 * time.Millisecond) // more than a page of a grep may take
	if n := src.reads.Load(); n != 0 || len(greps)+len(hits) != 0 {
		t.Errorf("a search did not wait: %d files read", n)
	}
	finish()
	if page := <-greps; !page.Complete || len(page.Matches) != 2 || page.Matches[0].Path != "f00042" || page.Matches[1].Path != "g" {
		t.Errorf("grep: %+v", page)
	}
	if page := <-hits; !page.Complete || page.Total != 2 {
		t.Errorf("search: %+v", page)
	}
	if n := src.reads.Load(); n > 12 {
		t.Errorf("%d files were read, so the index was not used", n)
	}
	for _, path := range []string{half, pipe} {
		if _, err := os.Lstat(path); err == nil {
			t.Errorf("%s is still there", path)
		}
	}
	if s := x.Stats(); s.Docs != 100 || s.LastError != nil {
		t.Errorf("%+v", s)
	}
}

func TestCloseWhileLoading(t *testing.T) {
	dir := t.TempDir()
	src := numbered(100)
	x := openSmall(t, dir, search.Limits{Text: 1 << 20})
	addAll(t, x, src)
	x.Close()
	before := segmentFiles(t, dir)

	x, pipe, finish := openLoading(t, dir)
	grep := make(chan api.GrepPage, 1)
	go func() {
		page, err := x.Grep(context.Background(), src, api.GrepOptions{Pattern: "unique00042mark"})
		if err != nil {
			t.Error(err)
		}
		grep <- page
	}()
	closed := make(chan struct{})
	go func() {
		x.Close()
		close(closed)
	}()
	select {
	case <-closed:
		t.Error("closed while the folder was still in use")
	case <-time.After(50 * time.Millisecond):
	}
	finish()
	<-closed
	if page := <-grep; len(page.Matches) != 1 {
		t.Errorf("a grep that waited: %+v", page)
	}
	if n, err := x.Add(t.Context(), src, src.Files(t.Context(), "", "")); n != 0 || err == nil {
		t.Errorf("added %d after closing, %v", n, err)
	}
	// What was not checked to the end is not known to be damaged.
	if _, err := os.Lstat(pipe); err != nil {
		t.Error(err)
	}
	os.Remove(pipe)
	if after := segmentFiles(t, dir); len(after) != len(before) {
		t.Errorf("segments %v, were %v", after, before)
	}
	if s := openSmall(t, dir, search.Limits{}).Stats(); s.Docs != 100 {
		t.Errorf("opened again: %+v", s)
	}
}

// The text of a document added early has the name of one that loading removes.
func TestLoadingSweepsNothingNew(t *testing.T) {
	dir := t.TempDir()
	_, src := drive(t, "a.docx", docx(t, "kept words"))
	x := openSmall(t, dir, search.Limits{})
	addAll(t, x, src)
	x.Close()
	for _, name := range segmentFiles(t, dir) {
		os.Remove(name)
	}

	x, _, finish := openLoading(t, dir)
	added := make(chan int, 1)
	go func() {
		n, err := x.Add(context.Background(), src, src.Files(context.Background(), "", ""))
		if err != nil {
			t.Error(err)
		}
		added <- n
	}()
	time.Sleep(20 * time.Millisecond)
	finish()
	if n := <-added; n != 1 {
		t.Errorf("added %d", n)
	}
	if kept, _ := filepath.Glob(filepath.Join(dir, "text-*.gz")); len(kept) != 1 {
		t.Errorf("kept %v", kept)
	}
	counting := &readCounter{Source: src}
	if page := ranked(t, x, counting, api.SearchOptions{Query: "kept"}); len(page.Hits) != 1 || counting.reads != 0 {
		t.Errorf("%+v after %d reads", page, counting.reads)
	}
}

// stopAfter is cancelled once it has been asked so many times.
type stopAfter struct {
	context.Context
	left int
}

func (c *stopAfter) Err() error {
	if c.left--; c.left < 0 {
		return context.Canceled
	}
	return nil
}

func TestLoadingStopsWithinASegment(t *testing.T) {
	dir := t.TempDir()
	x := openSmall(t, dir, search.Limits{Docs: 1000, Text: 1 << 20})
	addAll(t, x, numbered(100))
	x.Close()
	name := segmentFiles(t, dir)[0]
	all := &stopAfter{t.Context(), 1 << 30}
	if err := search.LoadUntil(all, name); err != nil {
		t.Fatal(err)
	}
	for reads := range 1<<30 - all.left {
		if err := search.LoadUntil(&stopAfter{t.Context(), reads}, name); !errors.Is(err, context.Canceled) {
			t.Errorf("stopped after %d reads: %v", reads, err)
		}
	}
}
