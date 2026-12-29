package search_test

import (
	"context"
	"fmt"
	"iter"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/search"
)

// either takes the small size of a short run.
func either(short, long int) int {
	if testing.Short() {
		return short
	}
	return long
}

// files is a Source in memory that counts its reads.
type files struct {
	list    []search.File
	content map[string]string // by path
	reads   atomic.Int64
}

func cid(text string) string {
	var blocks []string
	if text != "" {
		blocks = []string{api.HashBlock([]byte(text))}
	}
	return api.ContentID(int64(len(text)), blocks)
}

func newFiles(texts ...string) *files {
	f := &files{content: map[string]string{}}
	for i, text := range texts {
		f.put(fmt.Sprintf("f%05d", i), text)
	}
	return f
}

// put adds a file. Paths must come in order.
func (f *files) put(path, text string) {
	f.list = append(f.list, search.File{Path: path, ID: path, CID: cid(text), Rev: 1, Size: int64(len(text))})
	f.content[path] = text
}

func (f *files) Files(_ context.Context, _, from string) iter.Seq2[search.File, error] {
	return func(yield func(search.File, error) bool) {
		for _, file := range f.list {
			if file.Path >= from && !yield(file, nil) {
				return
			}
		}
	}
}

func (f *files) Read(_ context.Context, file search.File, buf []byte) ([]byte, error) {
	f.reads.Add(1)
	text, ok := f.content[file.Path]
	if !ok {
		return nil, api.Errorf(api.CodeNotFound, "gone")
	}
	return append(buf[:0], text...), nil
}

// openSmall opens an index with tiny limits; zero fields get a default.
func openSmall(t testing.TB, dir string, l search.Limits) *search.Index {
	t.Helper()
	or := func(v *int, d int) {
		if *v == 0 {
			*v = d
		}
	}
	or(&l.Docs, 40)
	or(&l.Text, 2000)
	or(&l.Segments, 3)
	or(&l.Idle, 3600)
	x, err := search.OpenWith(dir, l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { x.Close() })
	return x
}

func addAll(t testing.TB, x *search.Index, src search.Source) int {
	t.Helper()
	n, err := x.Add(t.Context(), src, src.Files(t.Context(), "", ""))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// found returns the paths that match and how many files were read to tell.
func found(t testing.TB, x *search.Index, src *files, pattern string) (paths []string, reads int) {
	t.Helper()
	before := src.reads.Load()
	page, err := x.Grep(t.Context(), src, api.GrepOptions{Pattern: pattern, Limit: api.MaxPage})
	if err != nil || !page.Complete {
		t.Fatalf("%q: %v, complete %v", pattern, err, page.Complete)
	}
	for _, m := range page.Matches {
		paths = append(paths, m.Path)
	}
	return paths, int(src.reads.Load() - before)
}

func numbered(n int) *files {
	f := newFiles()
	for i := range n {
		f.put(fmt.Sprintf("f%05d", i), fmt.Sprintf("common line\nunique%05dmark and tail %d\n", i, i%7))
	}
	return f
}

// onlyReads checks that each of some files is found by reading little else.
func onlyReads(t testing.TB, x *search.Index, src *files, at ...int) {
	t.Helper()
	for _, i := range at {
		paths, reads := found(t, x, src, fmt.Sprintf("unique%05dmark", i))
		if len(paths) != 1 || paths[0] != src.list[i].Path || reads > 12 {
			t.Fatalf("file %d: found %v with %d reads", i, paths, reads)
		}
	}
}

func TestIndexReadsOnlyCandidates(t *testing.T) {
	dir := t.TempDir()
	x := openSmall(t, dir, search.Limits{Text: 1 << 20, Docs: 25})
	src := numbered(400)
	if n := addAll(t, x, src); n != 400 {
		t.Fatalf("added %d", n)
	}
	x.Wait()
	s := x.Stats()
	if s.Docs != 400 || s.Segments > 3 || s.Segments == 0 || s.LastError != nil {
		t.Fatalf("after merging: %+v", s)
	}
	if on := segmentFiles(t, dir); len(on) != s.Segments {
		t.Fatalf("%d files for %d segments", len(on), s.Segments)
	}
	every := make([]int, 400)
	for i := range every {
		every[i] = i
	}
	onlyReads(t, x, src, every...)
	if paths, reads := found(t, x, src, "nowhere to be seen"); len(paths) != 0 || reads != 0 {
		t.Fatalf("no match: %v, %d reads", paths, reads)
	}
	if paths, _ := found(t, x, src, "(?i)UNIQUE00007MARK|unique00300mark"); len(paths) != 2 {
		t.Fatalf("either: %v", paths)
	}
	if n := addAll(t, x, src); n != 0 {
		t.Fatalf("added %d known files", n)
	}
	x.Close()

	again := openSmall(t, dir, search.Limits{})
	if got := again.Stats(); got.Docs != 400 || got.Bytes != s.Bytes {
		t.Fatalf("reopened: %+v, was %+v", got, s)
	}
	onlyReads(t, again, src, 0, 199, 399)
}

func TestNotTextIsKnown(t *testing.T) {
	x := openSmall(t, t.TempDir(), search.Limits{})
	src := newFiles("text here", "bin\x00ary here")
	addAll(t, x, src)
	for _, pattern := range []string{".", "here"} { // the first has no trigram
		before := src.reads.Load()
		page, err := x.Grep(t.Context(), src, api.GrepOptions{Pattern: pattern})
		if err != nil || page.Skipped != 1 || len(page.Matches) != 1 || src.reads.Load()-before != 1 {
			t.Fatalf("%q: %+v %v, %d reads", pattern, page, err, src.reads.Load()-before)
		}
	}
}

func TestOnlyWhatMatchesItsCIDIsKept(t *testing.T) {
	x := openSmall(t, t.TempDir(), search.Limits{})
	src := newFiles("good content", "other content", "third content")
	src.list[1].CID = cid("what was asked for") // the read comes back wrong
	src.list[2].CID = "not a content id"
	n := addAll(t, x, src)
	if s := x.Stats(); n != 1 || s.Docs != 1 || s.LastError == nil {
		t.Fatalf("added %d, %+v", n, s)
	}
	if paths, _ := found(t, x, src, "content"); len(paths) != 3 {
		t.Fatalf("found %v", paths)
	}
}

func TestWarmWaitsForEnough(t *testing.T) {
	x := openSmall(t, t.TempDir(), search.Limits{WarmFiles: 5, WarmBytes: 100})
	warm := func(src *files) int {
		x.Warm(src)
		x.Wait()
		return x.Stats().Docs
	}
	if n := warm(newFiles("a1x", "a2x", "a3x", "a4x", "a5x")); n != 0 {
		t.Fatalf("five small files: %d indexed", n)
	}
	if n := warm(newFiles("b1x", "b2x", "b3x", "b4x", "b5x", "b6x")); n != 6 {
		t.Fatalf("six files: %d indexed", n)
	}
	if n := warm(newFiles(strings.Repeat("long ", 30))); n != 7 {
		t.Fatalf("one long file: %d indexed", n)
	}
}

func TestMergeDropsWhatNobodyLooksUp(t *testing.T) {
	x := openSmall(t, t.TempDir(), search.Limits{Docs: 10, Segments: 1, Idle: 100, Text: 1 << 20, WarmFiles: 1000, WarmBytes: 1 << 30})
	src := numbered(10)
	addAll(t, x, src)
	x.Elapse(time.Hour)
	one := &files{list: src.list[3:4], content: src.content}
	found(t, x, one, "common") // looks up one of them
	more := newFiles()
	for i := range 10 {
		more.put(fmt.Sprintf("g%d", i), fmt.Sprintf("newer %d", i))
	}
	addAll(t, x, more)
	x.Wait()
	if s := x.Stats(); s.Docs != 11 || s.Segments != 1 {
		t.Fatalf("%+v", s)
	}
	if paths, reads := found(t, x, src, "unique00005mark"); len(paths) != 1 || reads != 9 {
		t.Fatalf("a dropped file is lost, or the one looked up was dropped: %v, %d reads", paths, reads)
	}
}

// Text with a matching line satisfies what the pattern needs of it.
func TestIndexNeverRulesOutAMatch(t *testing.T) {
	x := openSmall(t, t.TempDir(), search.Limits{Docs: 1 << 20, Text: 1 << 20})
	r := rand.New(rand.NewPCG(5, 6))
	src := newFiles()
	for i := range 300 {
		src.put(fmt.Sprintf("f%05d", i), randomText(r, 30))
	}
	addAll(t, x, src)
	matched, ruled := 0, 0
	for range either(300, 1500) {
		pattern, ignoreCase := randomPattern(r, 3), r.IntN(2) == 0
		page, err := search.Grep(t.Context(), src, api.GrepOptions{Pattern: pattern, IgnoreCase: ignoreCase, Limit: api.MaxPage})
		if err != nil {
			t.Fatal(err)
		}
		mayRead, err := x.May(pattern, ignoreCase)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range src.list {
			may := mayRead(f)
			has := slices.ContainsFunc(page.Matches, func(m api.Match) bool { return m.Path == f.Path })
			if has {
				matched++
				if !may {
					t.Fatalf("%q (ignore case %v) is ruled out for %q", pattern, ignoreCase, src.content[f.Path])
				}
			} else if !may {
				ruled++
			}
		}
	}
	if matched < either(200, 1000) || ruled < either(200, 1000) {
		t.Fatalf("too little was tried: %d matches, %d ruled out", matched, ruled)
	}
}

func TestIndexMatchesMem(t *testing.T) {
	for seed := range uint64(either(1, 6)) {
		dir := t.TempDir()
		r := rand.New(rand.NewPCG(seed, 11))
		limits := search.Limits{Docs: 1 + r.IntN(8), Text: 200 + r.IntN(2000), Segments: 1 + r.IntN(4), Idle: []int{-1, 3600}[r.IntN(2)]}
		sameAsMem(t, seed, 25, func(t *testing.T) func(context.Context, search.Source, api.GrepOptions) (api.GrepPage, error) {
			x := openSmall(t, dir, limits)
			return func(ctx context.Context, src search.Source, opt api.GrepOptions) (api.GrepPage, error) {
				switch r.IntN(40) {
				case 0, 1, 2, 3:
					x.Warm(src)
				case 4:
					x.Warm(src)
					x.Wait()
				case 5:
					x.Close()
					if r.IntN(2) == 0 {
						damage(t, r, dir)
					}
					x = openSmall(t, dir, limits)
				}
				return x.Grep(ctx, src, opt)
			}
		})
	}
}

func TestIndexConformance(t *testing.T) {
	apitest.Run(t, apitest.GrantByPath, func(t *testing.T) apitest.Open {
		m := apitest.NewMem("test")
		x := openSmall(t, t.TempDir(), search.Limits{})
		return func(_ *testing.T, g apitest.Grant) api.Drive {
			return searched{m.Open(g), func(ctx context.Context, src search.Source, opt api.GrepOptions) (api.GrepPage, error) {
				x.Warm(src)
				x.Wait()
				return x.Grep(ctx, src, opt)
			}}
		}
	})
}

// Greps, adds from several sources, merges and Close at the same time.
func TestIndexConcurrently(t *testing.T) {
	dir := t.TempDir()
	x := openSmall(t, dir, search.Limits{Docs: 7, Segments: 2, Text: 1 << 20})
	sources := []*files{numbered(60), numbered(90), newFiles("aaa", "bbb", "ccc\x00")}
	var wg, started sync.WaitGroup
	started.Add(len(sources))
	for n, src := range sources {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for round := range 4 {
				part := &files{list: src.list[round*len(src.list)/4:], content: src.content}
				x.Add(context.Background(), part, part.Files(context.Background(), "", ""))
				x.Warm(src)
			}
		}()
		go func() {
			defer wg.Done()
			ready := sync.OnceFunc(started.Done)
			defer ready()
			for i := range 40 {
				if i == 10+n {
					ready()
				}
				want, _ := search.Grep(context.Background(), src, api.GrepOptions{Pattern: "tail 3|bbb"})
				got, err := x.Grep(context.Background(), src, api.GrepOptions{Pattern: "tail 3|bbb"})
				if err != nil || !slices.EqualFunc(got.Matches, want.Matches, func(a, b api.Match) bool { return a.Path == b.Path && a.Line == b.Line }) {
					t.Errorf("source %d: %v, %d matches, want %d", n, err, len(got.Matches), len(want.Matches))
					return
				}
				x.Stats()
			}
		}()
	}
	started.Wait()
	x.Close()
	x.Warm(sources[0])
	wg.Wait()
	left := segmentFiles(t, dir)
	again := openSmall(t, dir, search.Limits{Segments: 100})
	if s := again.Stats(); s.Segments > len(left) {
		t.Fatalf("%+v from %d files", s, len(left))
	}
}

func TestGrepHasUnknownFilesIndexed(t *testing.T) {
	x := openSmall(t, t.TempDir(), search.Limits{Docs: 100, Text: 1 << 20, Segments: 4, Idle: 100, WarmFiles: 5, WarmBytes: 1 << 20})
	src := numbered(5)
	if found(t, x, src, "nothing like it"); x.Stats().Docs != 0 {
		t.Fatal("a few files were indexed")
	}
	src = numbered(20)
	found(t, x, src, "nothing like it")
	for deadline := time.Now().Add(10 * time.Second); x.Stats().Docs != 20; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%+v", x.Stats())
		}
	}
	src.reads.Store(0)
	if found(t, x, src, "nothing like it"); src.reads.Load() != 0 {
		t.Fatalf("%d files were read again", src.reads.Load())
	}
}

// Search over an index, search without one and a plain look at every line
// agree, on texts and patterns of every kind of key.
func TestIndexMatchesEveryLine(t *testing.T) {
	r := rand.New(rand.NewPCG(21, 34))
	matched, ruled := 0, 0
	for range either(4, 30) {
		src := newFiles()
		var texts []string
		for i := range 60 {
			text := search.SomeText(r, 25)
			texts = append(texts, text)
			src.put(fmt.Sprintf("f%05d", i), text)
		}
		x := openSmall(t, t.TempDir(), search.Limits{Docs: 1 + r.IntN(20), Text: 1 << 20, Segments: 1 + r.IntN(3)})
		addAll(t, x, src)
		x.Wait()
		for range either(150, 300) {
			opt := api.GrepOptions{Pattern: search.SomePattern(r, texts[r.IntN(len(texts))]), IgnoreCase: r.IntN(4) == 0, Limit: api.MaxPage}
			text := opt.Pattern
			if opt.IgnoreCase {
				text = "(?i)" + text
			}
			re, err := regexp.Compile(text)
			if err != nil {
				continue
			}
			var want []string
			for i, content := range texts {
				if !utf8.ValidString(content) || content == "" {
					continue
				}
				for n, line := range strings.Split(strings.TrimSuffix(content, "\n"), "\n") {
					if re.MatchString(strings.TrimSuffix(line, "\r")) {
						want = append(want, fmt.Sprintf("%s:%d", src.list[i].Path, n+1))
					}
				}
			}
			for name, index := range map[string]*search.Index{"with": x, "without": nil} {
				opt.Cursor = ""
				matches, _ := pages(t, func(ctx context.Context, o api.GrepOptions) (api.GrepPage, error) { return index.Grep(ctx, src, o) }, opt)
				var got []string
				for _, m := range matches {
					got = append(got, fmt.Sprintf("%s:%d", m.Path, m.Line))
				}
				if !slices.Equal(got, want) {
					t.Fatalf("%q (ignore case %v) %s an index:\n got %v\nwant %v", opt.Pattern, opt.IgnoreCase, name, got, want)
				}
			}
			mayRead, err := x.May(opt.Pattern, opt.IgnoreCase)
			if err != nil {
				t.Fatal(err)
			}
			matched += len(want)
			for _, f := range src.list {
				if !mayRead(f) {
					ruled++
				}
			}
		}
	}
	if matched < either(3000, 30000) || ruled < either(3000, 30000) {
		t.Fatalf("too little was tried: %d matches, %d ruled out", matched, ruled)
	}
}
