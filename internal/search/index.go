package search

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Index is an index of the trigrams, shapes, runs and words of file content,
// with the text taken out of documents, kept in one folder that one process
// owns. It knows content by cid, so it is never stale: what it does not know is
// read directly, and losing any part of it only costs time. A nil *Index
// searches by reading every file.
type Index struct {
	dir    string
	limits limits
	start  time.Time
	ctx    context.Context
	stop   context.CancelFunc
	wg     sync.WaitGroup
	seq    atomic.Uint64
	cur    atomic.Pointer[state]
	tables tables
	loaded chan struct{} // closed once cur has what the folder held

	mu      sync.Mutex // guards what follows, the refs of segments and stores of cur
	closed  bool
	merging bool
	warming bool
	queue   []Source
	pending int
	lastErr error
}

type limits struct {
	docs, text, pairs int // a segment is written when one of these is reached
	segments          int // more than this are merged
	idle              int // seconds without a lookup until a merge may drop a document
	warmFiles         int // a warm run indexes only when more files are unknown,
	warmBytes         int64
	noSync            bool // tests only: a full sync costs milliseconds
	// rows is the most files in a chunk of a listing. One change to a million
	// files took 1.1 ms with chunks of 64 and 0.7 ms from 512 up, where it copies
	// 70 KiB of a chunk and 16 KiB of the list.
	rows int
}

// worth reports whether so many unknown files should be indexed. A few are cheap
// to read, and those are often files that are saved again and again.
func (l limits) worth(files int, bytes int64) bool { return files > l.warmFiles || bytes > l.warmBytes }

var standard = limits{docs: 4000, text: 24 << 20, pairs: 4 << 20, segments: 8, idle: 24 * 60 * 60, warmFiles: 200, warmBytes: 1 << 20, rows: 512}

// The segments of a state never change after it is stored in cur.
type state struct {
	segs   []*segment // the largest first, as a file is most likely there
	recent recentFilters
}

// key is the start of a cid.
type key [16]byte

// find returns the segment that holds k and the number of its document there.
// Each segment has its own table, so that publishing one copies no other.
func (s *state) find(k key) (seg int, doc uint32, ok bool) {
	for i, one := range s.segs {
		if doc, ok = one.keys[k]; ok {
			return i, doc, true
		}
	}
	return 0, 0, false
}

// with returns a state with add in place of those of drop.
func (s *state) with(drop []*segment, add ...*segment) *state {
	segs := slices.DeleteFunc(slices.Clone(s.segs), func(one *segment) bool { return slices.Contains(drop, one) })
	segs = append(segs, add...)
	slices.SortStableFunc(segs, func(a, b *segment) int { return cmp.Compare(b.docs, a.docs) })
	return &state{segs: segs}
}

// Open opens the index in a folder, making the folder if needed. Damaged,
// foreign and half-written index files are removed. Checking them all reads the
// whole index, so that goes on after Open returns, and searches wait for it.
func Open(dir string) (*Index, error) { return open(dir) }

func open(dir string, options ...func(*Index)) (*Index, error) {
	x := &Index{dir: dir, limits: standard, start: time.Now(), loaded: make(chan struct{})}
	for _, option := range options {
		option(x)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	// On a full disk the index still answers with what it has.
	if probe, err := os.CreateTemp(dir, "probe-*"); err == nil {
		probe.Close()
		os.Remove(probe.Name())
	} else if !errors.Is(err, syscall.ENOSPC) {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	x.ctx, x.stop = context.WithCancel(context.Background())
	x.cur.Store(&state{})
	x.wg.Go(func() { x.load(entries) })
	return x, nil
}

func (x *Index) load(entries []os.DirEntry) {
	defer close(x.loaded)
	st := &state{}
	// Newest first, so that what a merge left behind holds nothing new.
	slices.Reverse(entries)
	for _, e := range entries {
		seq, half, ours := segmentName(e.Name())
		if !ours || e.IsDir() {
			continue
		}
		x.seq.Store(max(x.seq.Load(), seq))
		path := filepath.Join(x.dir, e.Name())
		if half {
			os.Remove(path)
			continue
		}
		s, _, err := loadSegmentUntil(x.ctx, path)
		if x.ctx.Err() != nil {
			// Closed before the check ended, which says nothing about the segment.
			if err == nil {
				s.file.Close()
			}
			break
		}
		if err != nil {
			os.Remove(path)
			continue
		}
		if !st.adds(s) {
			s.file.Close()
			os.Remove(path)
			continue
		}
		st = st.with(nil, s)
	}
	x.cur.Store(st)
	if x.ctx.Err() != nil {
		return
	}
	x.sweepText(entries)
	x.mu.Lock()
	x.startMerge()
	x.mu.Unlock()
}

// ready waits until the index knows what its folder held.
func (x *Index) ready(ctx context.Context) error {
	if x == nil {
		return nil
	}
	select {
	case <-x.loaded:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// adds reports whether s holds anything that the state does not.
func (s *state) adds(seg *segment) bool {
	for k := range seg.keys {
		if _, _, ok := s.find(k); !ok {
			return true
		}
	}
	return false
}

// Close stops the background work and closes the files.
func (x *Index) Close() error {
	if x == nil {
		return nil
	}
	x.mu.Lock()
	x.closed = true
	x.stop()
	x.mu.Unlock()
	x.wg.Wait()

	x.mu.Lock()
	defer x.mu.Unlock()
	st := x.cur.Load()
	for _, s := range st.segs {
		s.retire(false)
	}
	x.cur.Store(&state{})
	return nil
}

// acquire returns the current state and keeps its files until release.
func (x *Index) acquire() *state {
	x.mu.Lock()
	defer x.mu.Unlock()
	st := x.cur.Load()
	for _, s := range st.segs {
		s.refs++
	}
	return st
}

func (x *Index) release(st *state) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, s := range st.segs {
		s.refs--
		s.drop()
	}
}

// now counts the seconds since Open.
func (x *Index) now() uint32 { return uint32(time.Since(x.start) / time.Second) }

type verdict int

const (
	mayMatch verdict = iota
	cannotMatch
	notText
)

// filter is what the index knows about one query. It holds no files.
type filter struct {
	state  *state   // its tables only; its files may be closed
	may    []bitset // one per segment, nil means every document
	now    uint32
	failed bool          // a segment could not be read
	recent *recentFilter // set when this page reused an earlier filter

	unknown      int // files that had to be read because the index lacks them
	unknownBytes int64
}

func (x *Index) filter(q query) (*filter, error) {
	if x == nil {
		return nil, nil
	}
	st := x.acquire()
	defer x.release(st)
	f := &filter{state: st, may: make([]bitset, len(st.segs)), now: x.now()}
	for i, s := range st.segs {
		may, err := s.match(q)
		if err != nil {
			// Rule nothing out and retry the segment on the next page.
			f.failed = true
			continue
		}
		f.may[i] = may
	}
	return f, nil
}

func (f *filter) verdict(file File) verdict {
	if f == nil {
		return mayMatch
	}
	cid, ok := parseCID(file.CID)
	if !ok {
		return mayMatch
	}
	cid = keyFor(cid, file.Path)
	at, doc, ok := f.state.find(key(cid[:]))
	if !ok {
		if file.Size <= MaxFile {
			f.unknown++
			f.unknownBytes += file.Size
		}
		return mayMatch
	}
	s := f.state.segs[at]
	touch(s.seen, doc, f.now)
	switch {
	case s.state[doc]&stateText == 0:
		return notText
	case f.may[at] != nil && !f.may[at].has(doc):
		return cannotMatch
	}
	return mayMatch
}

func touch(seen []*atomic.Uint32, doc, now uint32) {
	// An older search may reach this document after a newer one.
	last := seen[doc]
	for prev := last.Load(); prev < now; prev = last.Load() {
		if last.CompareAndSwap(prev, now) {
			return
		}
	}
}

var hexValue = func() (t [256]byte) {
	for i := range t {
		t[i] = 0xff
	}
	for i, c := range []byte("0123456789abcdef") {
		t[c] = byte(i)
	}
	return t
}()

// parseCID reports false for anything but 64 hex characters.
func parseCID(s string) (cid [32]byte, ok bool) {
	if len(s) != 64 {
		return cid, false
	}
	var bad byte
	for i := range cid {
		high, low := hexValue[s[2*i]], hexValue[s[2*i+1]]
		bad |= high | low
		cid[i] = high<<4 | low
	}
	return cid, bad < 16
}

// Stats is the state of an index.
type Stats struct {
	Docs, Segments int
	Bytes          int64 // on disk
	Pending        int   // files a warm run has yet to read
	LastError      error
}

// Stats reports what the index holds.
func (x *Index) Stats() Stats {
	if x == nil {
		return Stats{}
	}
	<-x.loaded
	x.mu.Lock()
	defer x.mu.Unlock()
	st := x.cur.Load()
	out := Stats{Segments: len(st.segs), Pending: x.pending, LastError: x.lastErr}
	for _, s := range st.segs {
		out.Docs += s.docs
		out.Bytes += s.size
	}
	return out
}

func (x *Index) fail(err error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.lastErr = err
}

// Warm indexes in the background what src lists and the index does not know,
// if that is enough to be worth it. It returns at once.
func (x *Index) Warm(src Source) {
	if x == nil {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	switch {
	case x.closed:
	case !x.warming:
		x.warming = true
		x.wg.Add(1)
		go x.warmAll(src)
	default:
		// One run is waiting for each source that asked, up to a few.
		x.queue = slices.DeleteFunc(x.queue, func(other Source) bool { return same(src, other) })
		x.queue = append(x.queue, src)
		x.queue = x.queue[max(0, len(x.queue)-16):]
	}
}

func same(a, b Source) bool {
	return reflect.ValueOf(a).Comparable() && reflect.ValueOf(b).Comparable() && a == b
}

func (x *Index) warmAll(src Source) {
	defer x.wg.Done()
	for {
		x.warm(src)
		x.mu.Lock()
		if x.closed || len(x.queue) == 0 {
			x.warming, x.queue = false, nil
			x.mu.Unlock()
			return
		}
		src, x.queue = x.queue[0], x.queue[1:]
		x.mu.Unlock()
	}
}

func (x *Index) warm(src Source) {
	var unknown []File
	var size int64
	listed := map[key]bool{}
	<-x.loaded
	st, now := x.cur.Load(), x.now()
	for f, err := range src.Files(x.ctx, "", "") {
		if err != nil {
			x.fail(err)
			break
		}
		cid, ok := parseCID(f.CID)
		if !ok || f.Size > MaxFile {
			continue
		}
		cid = keyFor(cid, f.Path)
		k := key(cid[:])
		if at, doc, ok := st.find(k); ok {
			// Still in a drive, so not one to drop even if no search reaches it.
			touch(st.segs[at].seen, doc, now)
		} else if !listed[k] {
			listed[k] = true
			unknown = append(unknown, f)
			size += f.Size
		}
	}
	if !x.limits.worth(len(unknown), size) {
		return
	}
	x.setPending(len(unknown))
	defer x.setPending(0)
	_, err := x.Add(x.ctx, src, func(yield func(File, error) bool) {
		for i, f := range unknown {
			x.setPending(len(unknown) - i)
			if !yield(f, nil) {
				return
			}
		}
	})
	if err != nil && x.ctx.Err() == nil {
		x.fail(err)
	}
}

func (x *Index) setPending(n int) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.pending = n
}
