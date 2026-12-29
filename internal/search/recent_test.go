package search_test

import (
	"context"
	"io"
	"os"
	"reflect"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/search"
)

// Check the entire page against a direct scan. Count reads only when the
// last file is needed, so workers reading ahead cannot affect the count.
func recentPage(t *testing.T, x *search.Index, src search.Source, opt api.GrepOptions, reads int64) api.GrepPage {
	t.Helper()
	want, err := search.Grep(t.Context(), src, opt)
	if err != nil {
		t.Fatal(err)
	}
	c := &countingSource{Source: src}
	got, err := x.Grep(t.Context(), c, opt)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v: got %+v, %v, want %+v", opt, got, err, want)
	}
	if n := c.reads.Load(); reads >= 0 && n != reads {
		t.Fatalf("%+v: read %d files, want %d", opt, n, reads)
	}
	return got
}

func TestRecentPages(t *testing.T) {
	x := openSmall(t, t.TempDir(), search.Limits{WarmFiles: 1, WarmBytes: 1024})
	src := newFiles("alpha|bravo\ncafé", "alpha\nalpha", "bin\x00", "bravo", "CAFÉ", "café\nalpha|bravo")
	addAll(t, x, src)
	src.put("unindexed", "new alpha and café")

	// A cursor does not bind the caller to the same pattern options.
	cursor := recentPage(t, x, src, api.GrepOptions{Pattern: "alpha|bravo", Literal: true, Limit: 1}, -1).Cursor
	cursor = recentPage(t, x, src, api.GrepOptions{Pattern: "alpha|bravo", Cursor: cursor, Limit: 2}, -1).Cursor
	recentPage(t, x, src, api.GrepOptions{Pattern: "alpha|bravo", Cursor: cursor, Glob: "f*", Count: true}, -1)
	cursor = recentPage(t, x, src, api.GrepOptions{Pattern: "café", Limit: 1}, -1).Cursor
	recentPage(t, x, src, api.GrepOptions{Pattern: "café", Cursor: cursor, IgnoreCase: true}, -1)

	for _, caller := range []struct {
		pattern string
		limit   int
	}{{"alpha", 1}, {"alpha|bravo", 1}, {"café", 1}, {"alpha", 2}} {
		t.Run(caller.pattern, func(t *testing.T) {
			t.Parallel()
			opt := api.GrepOptions{Pattern: caller.pattern, Limit: caller.limit, Context: 1}
			for range 12 { // start again after each final page
				opt.Cursor = recentPage(t, x, src, opt, -1).Cursor
			}
		})
	}
}

func TestRecentAfterWritesAndMerge(t *testing.T) {
	x := openSmall(t, t.TempDir(), search.Limits{Segments: 2})
	opt := api.GrepOptions{Pattern: "needle", Limit: 1}
	for i, prefix := range []string{"a", "b", "c"} {
		src := newFiles()
		src.put(prefix+"0", prefix)
		src.put(prefix+"1", prefix+" needle\nneedle")
		addAll(t, x, src)
		x.Wait()
		if s := x.Stats(); s.Segments != []int{1, 2, 1}[i] || s.LastError != nil {
			t.Fatalf("after %s: %+v", prefix, s)
		}
		// A stale filter would read both new files as unknown.
		opt.Cursor = recentPage(t, x, src, opt, 1).Cursor
	}
}

type failedRead struct{ search.Source }

func (failedRead) Read(context.Context, search.File, []byte) ([]byte, error) {
	return nil, io.ErrUnexpectedEOF
}

func TestRecentReadFailures(t *testing.T) {
	dir := t.TempDir()
	x := openSmall(t, dir, search.Limits{})
	src := newFiles("alpha 1", "alpha 2", "other", "alpha 3")
	addAll(t, x, src)
	path := segmentFiles(t, dir)[0]
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	opt := api.GrepOptions{Pattern: "alpha", Limit: 1}
	first, err := search.Grep(t.Context(), src, opt)
	if err != nil {
		t.Fatal(err)
	}
	opt.Cursor = first.Cursor
	if _, err := x.Grep(t.Context(), failedRead{src}, opt); err != io.ErrUnexpectedEOF {
		t.Fatalf("read error: %v", err)
	}
	write(t, path, nil)
	recentPage(t, x, src, opt, 4) // failed page left no filter, unreadable segment rules nothing out
	write(t, path, data)
	opt.Cursor = recentPage(t, x, src, opt, 3).Cursor                    // retry the segment
	recentPage(t, x, src, api.GrepOptions{Pattern: "lph", Limit: 1}, -1) // another search
	write(t, path, nil)
	recentPage(t, x, src, opt, 2) // use the last good filter
	recentPage(t, x, src, opt, 3) // the final page released it
}
