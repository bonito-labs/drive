package search

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// farFiles is a Source on which every read takes 100 ms.
type farFiles struct {
	list    []File
	content map[string][]byte
	ahead   int
	wrong   map[string]error // nil for content that is not the file's

	mu              sync.Mutex
	reads           map[string]int
	now, most       int
	bytes, mostByte int64
}

func newFarFiles(ahead int) *farFiles {
	return &farFiles{content: map[string][]byte{}, ahead: ahead, wrong: map[string]error{}, reads: map[string]int{}}
}

func (s *farFiles) put(path string, data []byte) {
	s.list = append(s.list, File{Path: path, ID: path, CID: contentID(data), Rev: 1, Size: int64(len(data))})
	s.content[path] = data
}

func (s *farFiles) ReadsAhead() int { return s.ahead }

func (s *farFiles) ReadLater(ctx context.Context, f File, buf []byte) ([]byte, error) {
	return s.Read(ctx, f, buf)
}

func (s *farFiles) Files(context.Context, string, string) iter.Seq2[File, error] {
	return func(yield func(File, error) bool) {
		for _, f := range s.list {
			if !yield(f, nil) {
				return
			}
		}
	}
}

func (s *farFiles) Read(ctx context.Context, f File, buf []byte) ([]byte, error) {
	s.count(f, 1)
	defer s.count(f, -1)
	select {
	case <-time.After(100 * time.Millisecond):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err, ok := s.wrong[f.Path]; ok {
		return append(buf[:0], strings.Repeat("?", int(f.Size))...), err
	}
	return append(buf[:0], s.content[f.Path]...), nil
}

func (s *farFiles) count(f File, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n > 0 {
		s.reads[f.Path]++
	}
	s.now += n
	s.bytes += int64(n) * f.Size
	s.most, s.mostByte = max(s.most, s.now), max(s.mostByte, s.bytes)
}

func padded(text string, size int) []byte {
	return append([]byte(text), strings.Repeat(" ", size-len(text))...)
}

func openTemp(t *testing.T) *Index {
	t.Helper()
	x, err := open(t.TempDir(), func(x *Index) { x.limits.noSync = true })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { x.Close() })
	return x
}

func nothingHeld(t *testing.T) {
	t.Helper()
	if !memory.TryAcquire(4 * MaxFile) {
		t.Fatal("memory is still held")
	}
	memory.Release(4 * MaxFile)
}

func TestAddReadsAheadOfASlowSource(t *testing.T) {
	for _, c := range []struct {
		ahead, files, size, most int
		took                     time.Duration
	}{
		{1, 16, 20, 1, 1600 * time.Millisecond},
		{8, 80, 20, 8, time.Second},
		{8, 8, 4 << 20, 4, 200 * time.Millisecond},
		{8, 3, aheadBytes + 1, 1, 300 * time.Millisecond},
	} {
		synctest.Test(t, func(t *testing.T) {
			x, src := openTemp(t), newFarFiles(c.ahead)
			for i := range c.files {
				src.put(fmt.Sprintf("%03d", i), padded(fmt.Sprint(i), c.size))
			}
			start := time.Now()
			n, err := x.Add(t.Context(), src, src.Files(t.Context(), "", ""))
			if err != nil || n != c.files {
				t.Fatal(n, err)
			}
			if took := time.Since(start); took != c.took || src.most != c.most {
				t.Errorf("%+v: took %v with %d reads at once", c, took, src.most)
			}
			nothingHeld(t)
		})
	}
}

func TestAddReadsAheadPastTrouble(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x, src := openTemp(t), newFarFiles(8)
		x.limits.docs = 7 // several segments, each written while reads are under way
		for i := range 40 {
			src.put(fmt.Sprintf("%03d", i), fmt.Appendf(nil, "text %d", i))
			src.put(fmt.Sprintf("%03d-copy", i), fmt.Appendf(nil, "text %d", i))
		}
		src.wrong["003"], src.wrong["003-copy"] = nil, nil
		src.wrong["011"] = api.Errorf(api.CodeNotFound, "gone") // its copy is there
		broken := errors.New("broken")
		src.wrong["020"], src.wrong["020-copy"] = broken, broken
		n, err := x.Add(t.Context(), src, src.Files(t.Context(), "", ""))
		if err != nil || n != 38 || x.Stats().Docs != 38 {
			t.Fatal(n, err, x.Stats())
		}
		if err := x.Stats().LastError; !errors.Is(err, broken) {
			t.Error(err)
		}
		for path, n := range src.reads {
			if n != 1 {
				t.Errorf("%s was read %d times", path, n)
			}
		}
		if got := len(src.reads); got != 43 {
			t.Errorf("%d files were read, want 40 and the copies of 3", got)
		}
		nothingHeld(t)
	})
}

func TestAddReadsAheadUntilCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x, src := openTemp(t), newFarFiles(8)
		for i := range 80 {
			src.put(fmt.Sprintf("%03d", i), fmt.Appendf(nil, "text %d", i))
		}
		ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
		defer cancel()
		if n, err := x.Add(ctx, src, src.Files(ctx, "", "")); n != 16 || !errors.Is(err, context.DeadlineExceeded) {
			t.Error(n, err)
		}
		if src.now != 0 {
			t.Errorf("%d reads go on", src.now)
		}
		nothingHeld(t)
		if err := x.Stats().LastError; err != nil {
			t.Error(err)
		}
	})
}

func TestSearchSharesOutTheFilesItReads(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(8)) // as many workers on every machine
	for _, c := range []struct {
		size     int
		took     time.Duration
		complete bool
	}{
		{100 << 10, 1300 * time.Millisecond, true}, // one after another they would take 10 s
		{batchBytes, 2100 * time.Millisecond, false},
	} {
		synctest.Test(t, func(t *testing.T) {
			src := newFarFiles(8)
			for i := range 100 {
				src.put(fmt.Sprintf("%03d.txt", i), padded(fmt.Sprintf("needle%d", i), c.size))
			}
			start := time.Now()
			page, err := (*Index)(nil).Search(t.Context(), src, api.SearchOptions{Query: "needle7"})
			if err != nil {
				t.Fatal(err)
			}
			took := time.Since(start) - 100*time.Millisecond // for the lines of the hit
			if len(page.Hits) != 1 || page.Complete != c.complete || took != c.took {
				t.Errorf("files of %d bytes: %d hits, complete %v, after %v", c.size, len(page.Hits), page.Complete, took)
			}
			if src.mostByte > batchBytes {
				t.Errorf("%d bytes were on their way at once", src.mostByte)
			}
		})
	}
}

func TestSmallNeighboursAreReadByOneWorker(t *testing.T) {
	for _, c := range []struct {
		size int64
		want int
	}{{0, batchFiles}, {100, batchFiles}, {2 << 10, 32}, {60 << 10, 2}, {64 << 10, 1}, {5 << 20, 1}} {
		files := make([]File, 100)
		for i := range files {
			files[i].Size = c.size
		}
		if got := len(firstRun(files)); got != c.want {
			t.Errorf("%d files of %d bytes, want %d", got, c.size, c.want)
		}
	}
	if len(firstRun(nil)) != 0 || len(firstRun(make([]File, 3))) != 3 {
		t.Error("the end of the files")
	}
}
