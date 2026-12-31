// Package search finds lines in the files of a drive.
package search

import (
	"cmp"
	"context"
	"fmt"
	"iter"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

const (
	// MaxFile is the longest file that is searched. Longer ones count as skipped.
	MaxFile = 64 << 20
	// budget is how long one page may take before it returns what it has.
	budget       = 700 * time.Millisecond
	defaultLimit = 100
	// maxCounts ends a page that counts, once it has this many texts.
	maxCounts = 10_000

	// Files are handed to workers in batches that grow, so that a first match
	// comes back at once and a long search does not spend its time on hand-offs.
	batchFiles = 64
	batchBytes = 1 << 20
)

// memory bounds the text that all searches of this process hold at once.
var memory = semaphore.NewWeighted(4 * MaxFile)

// File is one file as a search sees it.
type File struct {
	Path, ID, CID string
	Rev, Size     int64
}

// Source is what one caller may search.
type Source interface {
	// Files yields every live file in a folder that the caller may see, ordered
	// by path as bytes, starting at the path from. A missing folder is CodeNotFound.
	Files(ctx context.Context, folder, from string) iter.Seq2[File, error]
	// Read returns the content of the file at its rev, reusing buf if it is long enough.
	Read(ctx context.Context, f File, buf []byte) ([]byte, error)
}

// slowSource is a Source whose reads may wait for a network.
type slowSource interface {
	// ReadsAhead returns how many files the index may read at once, or 0 if
	// reads do not wait.
	ReadsAhead() int
	// ReadLater is Read for the index, for which nobody waits.
	ReadLater(ctx context.Context, f File, buf []byte) ([]byte, error)
}

func readsAhead(src Source) int {
	if s, ok := src.(slowSource); ok {
		return s.ReadsAhead()
	}
	return 0
}

// aheadBytes is the most that is read ahead for the index, unless one file is
// longer. It fills a line of 1 Gbit/s on which an answer takes 100 ms.
const aheadBytes = 16 << 20

// Grep searches without an index.
func Grep(ctx context.Context, src Source, opt api.GrepOptions) (api.GrepPage, error) {
	return (*Index)(nil).Grep(ctx, src, opt)
}

type job struct {
	file  File
	skip  int
	at    int64 // where line skip ends, or 0 when that is not known
	known bool  // the index says it is not text
	found []api.Match
	ends  []int // where the line of each match ends, counted from base
	base  int64
	count map[string]int
	text  bool
	err   error
}

type batch struct {
	jobs []*job
	size int64
	done chan struct{}
}

// Grep returns one page of matches in path order. It reflects every commit made
// before it started: files the index does not know yet are read directly. When
// those are many it also has them indexed, so src must stay usable afterwards.
func (x *Index) Grep(ctx context.Context, src Source, opt api.GrepOptions) (page api.GrepPage, err error) {
	p, err := compile(opt)
	if err != nil {
		return api.GrepPage{}, err
	}
	var glob *regexp.Regexp
	if opt.Glob != "" {
		if glob, err = names.Glob(opt.Glob); err != nil {
			return api.GrepPage{}, err
		}
	}
	if opt.Folder != "" {
		if opt.Folder, err = names.Clean(opt.Folder); err != nil {
			return api.GrepPage{}, err
		}
	}
	if opt.Context < 0 || opt.Context > api.MaxContext {
		return api.GrepPage{}, api.Errorf(api.CodeInvalid, "Context can be 0 to %d lines.", api.MaxContext)
	}
	from, err := parseCursor(opt.Cursor)
	if err != nil {
		return api.GrepPage{}, err
	}
	limit := opt.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	limit = min(limit, api.MaxPage)

	if err := x.ready(ctx); err != nil {
		return api.GrepPage{}, err
	}
	deadline := time.Now().Add(budget)
	outer := ctx
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	filter, err := x.pageFilter(p, opt.Cursor)
	if err != nil {
		return api.GrepPage{}, err
	}

	// Files are searched side by side and answered in order.
	workers := min(runtime.GOMAXPROCS(0), 8)
	todo, order := make(chan *batch), make(chan *batch, 2*workers)
	for range workers {
		go func() {
			var buf []byte
			auto := newDFA(p.prog)
			for b := range todo {
				for _, j := range b.jobs {
					if j.err == nil && !j.known {
						buf = j.run(ctx, src, p, auto, opt, limit+1, buf)
					}
				}
				close(b.done)
			}
		}()
	}
	go func() {
		defer close(todo)
		defer close(order)
		defer func() {
			if x != nil && x.limits.worth(filter.unknown, filter.unknownBytes) {
				x.Warm(src)
			}
		}()
		next, most := &batch{done: make(chan struct{})}, 1
		send := func() bool {
			b := next
			next, most = &batch{done: make(chan struct{})}, min(2*most, batchFiles)
			for _, to := range []chan *batch{todo, order} {
				select {
				case to <- b:
				case <-ctx.Done():
					return false
				}
			}
			return true
		}
		for f, err := range src.Files(ctx, opt.Folder, from.path) {
			skip, at, known := 0, int64(0), false
			if err == nil {
				if glob != nil && !glob.MatchString(f.Path) {
					continue
				}
				if f.Path == from.path {
					if from.line == wholeFile {
						continue
					}
					skip = from.line
					if f.CID == from.cid {
						at = from.at
					}
				}
				verdict := filter.verdict(f)
				if verdict == cannotMatch {
					continue
				}
				known = verdict == notText
				if !known {
					next.size += f.Size
				}
			}
			next.jobs = append(next.jobs, &job{file: f, skip: skip, at: at, known: known, err: err})
			if (len(next.jobs) >= most || next.size >= batchBytes) && !send() || err != nil {
				break
			}
		}
		if len(next.jobs) > 0 {
			send()
		}
	}()

	page = api.GrepPage{Matches: []api.Match{}, Complete: true}
	skipped := 0 // up to the last match, as the next page goes on from there
	next := ""
	counts := map[string]int{}
	defer func() {
		filter.endPage(p, err == nil && page.Cursor != "")
		if err != nil {
			return
		}
		for of, lines := range counts {
			page.Counts = append(page.Counts, api.Count{Of: of, Lines: lines})
		}
		slices.SortFunc(page.Counts, func(a, b api.Count) int { return strings.Compare(a.Of, b.Of) })
	}()
	for b := range order {
		select {
		case <-b.done:
		case <-outer.Done():
			return api.GrepPage{}, outer.Err()
		}
		for _, j := range b.jobs {
			if j.err != nil {
				return api.GrepPage{}, cmp.Or(outer.Err(), j.err)
			}
			if !j.text {
				page.Skipped++
			}
			for of, lines := range j.count {
				counts[of] += lines
			}
			for i, m := range j.found {
				if len(page.Matches) == limit {
					page.Cursor, page.Complete, page.Skipped = next, false, skipped
					return page, nil
				}
				skipped = page.Skipped
				m.Path, m.ID, m.Rev = j.file.Path, j.file.ID, j.file.Rev
				if page.Matches = append(page.Matches, m); len(page.Matches) == limit {
					next = cursorAfter(j.file, m.Line, j.base+int64(j.ends[i]))
				}
			}
		}
		if time.Now().After(deadline) || len(counts) >= maxCounts {
			page.Cursor, page.Complete = cursor(b.jobs[len(b.jobs)-1].file.Path, wholeFile), false
			return page, nil
		}
	}
	return page, outer.Err()
}

func (j *job) run(ctx context.Context, src Source, p *pattern, auto *dfa, opt api.GrepOptions, limit int, buf []byte) []byte {
	if j.file.Size > MaxFile {
		j.text = false
		return buf
	}
	if j.err = memory.Acquire(ctx, j.file.Size); j.err != nil {
		return buf
	}
	defer memory.Release(j.file.Size)
	if parts, ok := src.(blockSource); ok && j.at > 0 && !opt.Count {
		if buf, ok = j.resume(ctx, parts, p, auto, opt.Context, limit, buf); ok {
			return buf
		}
	}
	text, err := src.Read(ctx, j.file, buf)
	if err != nil {
		// Purged since the listing. It is no longer there to be found.
		if api.CodeOf(err) != api.CodeNotFound {
			j.err = err
		}
		return buf
	}
	if opt.Count {
		j.count, j.text = p.count(text, j.file.Path, auto)
	} else {
		j.found, j.ends, j.text = p.scan(text, j.skip, opt.Context, limit, auto)
	}
	if cap(text) > 1<<20 {
		return nil
	}
	return text[:0]
}

const wholeFile = 1<<31 - 1

func cursor(path string, line int) string { return path + "\x00" + strconv.Itoa(line) }

// cursorAfter is a cursor for what follows a line of f that ends at the offset
// end. When f has blocks before that, it also names the content and the offset,
// so that the next page need not read them again.
func cursorAfter(f File, line int, end int64) string {
	c := cursor(f.Path, line)
	if f.Size > api.BlockSize {
		c += fmt.Sprintf("\x00%d\x00%s", min(end+1, f.Size), f.CID)
	}
	return c
}

// place is where a page starts: after a line of a file. The line ends at the
// offset at in the content cid, if the cursor says so.
type place struct {
	path string
	line int
	at   int64
	cid  string
}

func parseCursor(s string) (p place, err error) {
	if s == "" {
		return place{}, nil
	}
	fields := strings.Split(s, "\x00")
	ok := len(fields) == 2 || len(fields) == 4
	if ok {
		p.path = fields[0]
		p.line, err = strconv.Atoi(fields[1])
		ok = err == nil && p.line >= 0
	}
	if ok && len(fields) == 4 {
		p.cid = fields[3]
		p.at, err = strconv.ParseInt(fields[2], 10, 64)
		ok = err == nil && p.at > 0
	}
	if !ok {
		return place{}, api.Errorf(api.CodeInvalid, "That cursor did not come from this search. Start again without one.")
	}
	return p, nil
}

// Over searches any drive through its public methods.
func Over(d api.Drive) Source { return over{d} }

type over struct{ api.Drive }

func (o over) Files(ctx context.Context, folder, from string) iter.Seq2[File, error] {
	return func(yield func(File, error) bool) {
		var all []File
		opt := api.ListOptions{Folder: folder, Recursive: true}
		for {
			page, err := o.List(ctx, opt)
			if err != nil {
				yield(File{}, err)
				return
			}
			for _, e := range page.Entries {
				if e.Kind == api.File && e.Path >= from {
					all = append(all, File{e.Path, e.ID, e.CID, e.Rev, e.Size})
				}
			}
			if opt.Cursor = page.Cursor; opt.Cursor == "" {
				break
			}
		}
		slices.SortFunc(all, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
		for _, f := range all {
			if !yield(f, nil) {
				return
			}
		}
	}
}

func (o over) Read(ctx context.Context, f File, buf []byte) ([]byte, error) {
	r, err := api.OpenFile(ctx, o.Drive, f.ID, f.Rev)
	if err != nil {
		return nil, err
	}
	buf = slices.Grow(buf[:0], int(r.Entry.Size))[:r.Entry.Size]
	if _, err := r.ReadAt(buf, 0); err != nil {
		return nil, err
	}
	return buf, nil
}
