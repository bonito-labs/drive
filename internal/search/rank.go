package search

// Ranked search. Every file of the source is weighed by the same counts,
// whether they come out of the index or out of the file read now, so the
// index changes how long an answer takes and nothing else. All that is counted
// over many files, such as how rare a word is, is counted over the files of
// this source alone.

import (
	"cmp"
	"context"
	"math"
	"path"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/semaphore"
	"golang.org/x/text/unicode/norm"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/doctext"
	"github.com/bonito-labs/drive/internal/names"
)

const (
	// searchBudget is how long one search may spend reading files.
	searchBudget = 2 * time.Second
	defaultHits  = 10

	// BM25 as it is usually set. A word of a path is worth more than one in a
	// text, however short: that can count for 1/(1-lengthPull).
	saturation = 1.2
	lengthPull = 0.75
	pathWeight = 5

	// maxLater is how many files a worker puts off reading, as there may be a million.
	maxLater = 1 << 14
)

// found is a file that may be an answer, with its counts: how often each term
// and then each phrase is in its text, and then the same for its path.
type found struct {
	file      File
	counts    []uint32
	length    uint32
	state     byte
	all       bool
	nameMatch byte
	// guess is set while it is only known to have the words of a phrase, not
	// that they follow one another.
	guess bool
	score float64
}

// tally adds up what the files of a search hold.
type tally struct {
	q       *sought
	files   int
	texts   int // files with words
	length  uint64
	unread  int
	holding []int // files that have each term, then each phrase
	matches []found
	arena   []uint32
}

func (q *sought) width() int { return len(q.terms) + len(q.phrases) }

func newTally(q *sought) *tally { return &tally{q: q, holding: make([]int, q.width())} }

// add takes a file with its counts, the text's and then the path's.
func (t *tally) add(f File, counts []uint32, length uint32, state byte, guess bool) {
	t.files++
	if state&stateWords != 0 {
		t.texts++
		t.length += uint64(length)
	}
	if state&stateUnread != 0 && !noText[strings.ToLower(path.Ext(f.Path))] {
		t.unread++
	}
	q, width := t.q, t.q.width()
	var sum [maxTerms + maxPhrases]uint32
	seen := false
	for i := range width {
		if sum[i] = counts[i] + counts[width+i]; sum[i] > 0 {
			t.holding[i]++
			seen = true
		}
	}
	if !seen {
		return
	}
	answers, all := q.answers(sum[:len(q.terms)], sum[len(q.terms):width])
	if !answers {
		return
	}
	if len(t.arena)+len(counts) > cap(t.arena) {
		t.arena = make([]uint32, 0, max(1024, min(2*cap(t.arena), 1<<18)))
	}
	at := len(t.arena)
	t.arena = append(t.arena, counts...)
	t.matches = append(t.matches, found{file: f, counts: t.arena[at:], length: length, state: state, all: all, guess: guess})
}

func (t *tally) merge(other *tally) {
	t.files += other.files
	t.texts += other.texts
	t.length += other.length
	t.unread += other.unread
	for i, n := range other.holding {
		t.holding[i] += n
	}
	t.matches = append(t.matches, other.matches...)
}

// weigh scores the matches and returns the weight of each term and phrase: how
// rare it is, which for a phrase is the sum of its words. That of a phrase only
// helps to pick the lines to show.
func (t *tally) weigh(query string) []float64 {
	q := t.q
	weight := make([]float64, q.width())
	for i := range q.terms {
		weight[i] = math.Log(1 + (float64(t.files-t.holding[i])+0.5)/(float64(t.holding[i])+0.5))
	}
	for p, words := range q.phrases {
		for _, i := range words {
			weight[len(q.terms)+p] += weight[i]
		}
	}
	// Pasted paths can use decomposed names or Windows separators.
	if len(query) <= maxQuery {
		query = strings.ReplaceAll(norm.NFC.String(query), `\`, "/")
	}
	byPath := strings.Contains(query, "/")
	for i := range t.matches {
		m := &t.matches[i]
		t.score(m, weight)
		// A test or a guide may repeat a name more than the file itself.
		if m.all {
			base := m.file.Path
			if !byPath {
				base = path.Base(base)
			}
			switch {
			case strings.EqualFold(base, query):
				m.nameMatch = 2
			case strings.EqualFold(strings.TrimSuffix(base, path.Ext(base)), query):
				m.nameMatch = 1
			}
		}
	}
	return weight
}

func (t *tally) score(m *found, weight []float64) {
	width := t.q.width()
	average := max(1, float64(t.length)/float64(max(1, t.texts)))
	long := 1 - lengthPull + lengthPull*float64(m.length)/average
	m.score = 0
	for _, k := range t.q.scoring {
		tf := float64(m.counts[k])/long + pathWeight*float64(m.counts[width+k])
		if tf > 0 {
			m.score += weight[k] * tf * (saturation + 1) / (tf + saturation)
		}
	}
}

// before orders answers, the best first.
func before(a, b *found) int {
	if a.all != b.all {
		if a.all {
			return -1
		}
		return 1
	}
	return cmp.Or(
		cmp.Compare(b.nameMatch, a.nameMatch),
		cmp.Compare(b.score, a.score),
		cmp.Compare(a.file.Path, b.file.Path),
	)
}

// ranks holds the best n answers.
type ranks struct {
	n   int
	top []*found
}

func (r *ranks) full() bool { return len(r.top) == r.n }

func (r *ranks) add(m *found) {
	if r.full() && before(m, r.top[r.n-1]) >= 0 {
		return
	}
	at, _ := slices.BinarySearchFunc(r.top, m, before)
	r.top = slices.Insert(r.top, at, m)
	r.top = r.top[:min(len(r.top), r.n)]
}

// best returns the first n answers, the number confirmed and whether any
// guesses remain. Confirm a match past the page before stopping early.
// Every remaining guess could have the words of a phrase in the wrong order.
func (r *ranking) best(ctx context.Context, n int) (top []*found, total int, more bool) {
	first := ranks{n: n}
	var guesses []*found
	for i := range r.all.matches {
		if m := &r.all.matches[i]; m.guess {
			guesses = append(guesses, m)
		} else {
			first.add(m)
			total++
		}
	}
	slices.SortFunc(guesses, before)
	readers := make([]reader, min(runtime.GOMAXPROCS(0), 8))
	for i := range readers {
		readers[i].q = r.q
	}
	for size := 4 * len(readers); len(guesses) > 0; size = min(2*size, 1024) {
		if total > n && before(first.top[n-1], guesses[0]) < 0 {
			return first.top, total, true
		}
		batch := guesses[:min(size, len(guesses))]
		guesses = guesses[len(batch):]
		var next atomic.Int64
		var wg sync.WaitGroup
		for i := range readers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for ctx.Err() == nil {
					at := int(next.Add(1)) - 1
					if at >= len(batch) {
						return
					}
					r.settle(ctx, batch[at], &readers[i])
				}
			}()
		}
		wg.Wait()
		for _, m := range batch {
			if !m.guess {
				first.add(m)
				total++
			}
		}
		if r.late.Load() || ctx.Err() != nil {
			return first.top, total, true
		}
	}
	return first.top, total, false
}

// settle reads a file to see whether it has the phrases. It stays a guess if it
// turns out to be no answer or could not be read.
func (r *ranking) settle(ctx context.Context, m *found, words *reader) {
	if time.Now().After(r.deadline) {
		r.late.Store(true)
		return
	}
	text, _, state, buf, err := r.text(ctx, m.file, words.buf)
	words.buf = buf
	if err != nil {
		if api.CodeOf(err) != api.CodeNotFound {
			r.fail(err)
		}
		return
	}
	if state&stateWords == 0 {
		return
	}
	q, width := r.q, r.q.width()
	clear(m.counts[:width])
	words.count(text, m.counts[:width])
	var sum [maxTerms + maxPhrases]uint32
	for i := range width {
		sum[i] = m.counts[i] + m.counts[width+i]
	}
	if answers, _ := q.answers(sum[:len(q.terms)], sum[len(q.terms):width]); answers {
		m.guess = false
	}
}

// reader counts the words of one text after another.
type reader struct {
	q      *sought
	cutter cutter
	buf    []byte
	recent []uint64
}

// count adds to counts, which has room for every term and phrase, what text
// holds, and returns how many words it has.
func (r *reader) count(text []byte, counts []uint32) (length uint32) {
	q := r.q
	if len(r.recent) < q.longest {
		r.recent = make([]uint64, q.longest)
	}
	r.cutter.cut(text, func(w wordAt) {
		if i := slices.Index(q.terms, w.term); i >= 0 {
			counts[i]++
		}
		if w.kind != part {
			return
		}
		length++
		if len(q.phrases) == 0 {
			return
		}
		r.recent[int(length)%len(r.recent)] = w.term
	phrases:
		for p, words := range q.phrases {
			n := len(words)
			if int(length) < n || w.term != q.terms[words[n-1]] {
				continue
			}
			for back := 1; back < n; back++ {
				if r.recent[(int(length)-back)%len(r.recent)] != q.terms[words[n-1-back]] {
					continue phrases
				}
			}
			counts[len(q.terms)+p]++
		}
	})
	return length
}

// ranking is one search under way.
type ranking struct {
	x        *Index
	src      Source
	q        *sought
	deadline time.Time
	late     atomic.Bool // some file was not looked at
	// room is for the bytes on their way from a slow source, and else nil. All of
	// them arrive before the answer, which may take long on a narrow line.
	room *semaphore.Weighted

	mu  sync.Mutex
	all *tally
	err error
}

// view is what the segments of an index say about the words of one query.
type view struct {
	state *state // its tables only; its files may be closed
	segs  []segmentWords
}

type segmentWords struct {
	seg *segment
	tf  [][]uint32 // by term and then document; nil when no document has it
	ok  bool
}

func (x *Index) view(q *sought) *view {
	if x == nil {
		return nil
	}
	st := x.acquire()
	defer x.release(st)
	v := &view{state: st, segs: make([]segmentWords, len(st.segs))}
	for i, s := range st.segs {
		one := segmentWords{seg: s, tf: make([][]uint32, len(q.terms)), ok: true}
		for k, term := range q.terms {
			var tf []uint32
			err := s.postingsOf(term, func(doc, n uint32) {
				if tf == nil {
					tf = make([]uint32, s.docs)
				}
				tf[doc] = n
			})
			if err != nil {
				// A segment that cannot be read says nothing.
				x.fail(err)
				one.ok = false
				break
			}
			one.tf[k] = tf
		}
		v.segs[i] = one
	}
	return v
}

// look takes from the index what it knows of a file. A file the index holds
// may still need a read if its segment failed or a phrase needs checking.
// The index knows how often a word occurs but not where.
func (v *view) look(q *sought, cid [32]byte, counts []uint32, now uint32) (length uint32, state byte, known, held, guess bool) {
	at, doc, ok := v.state.find(key(cid[:]))
	if !ok {
		return 0, 0, false, false, false
	}
	if !v.segs[at].ok {
		return 0, 0, false, true, false
	}
	one := &v.segs[at]
	touch(one.seg.seen, doc, now)
	for k, tf := range one.tf {
		if tf != nil {
			counts[k] = tf[doc]
		}
	}
phrases:
	for p, words := range q.phrases {
		var needed [maxTerms]uint16
		for _, i := range words {
			needed[i]++
			if counts[i] < uint32(needed[i]) {
				continue phrases
			}
		}
		guess = true
		if q.asked[p] {
			counts[len(q.terms)+p] = 1
		}
	}
	return one.seg.words[doc], one.seg.state[doc], true, true, guess
}

// text returns the text whose words a file has, from what was kept if it is a
// document.
func (r *ranking) text(ctx context.Context, f File, buf []byte) (text []byte, places []doctext.Place, state byte, kept []byte, err error) {
	if f.Size > MaxFile {
		return nil, nil, stateUnread, buf, nil
	}
	if doctext.Format(f.Path) != "" {
		if cid, ok := parseCID(f.CID); ok {
			cid = keyFor(cid, f.Path)
			if text, places, ok := r.x.keptText(key(cid[:])); ok {
				return text, places, stateWords, buf, nil
			}
		}
	}
	// A document takes far more to unpack than it is long, so only a few are
	// taken apart at once.
	held := f.Size
	if doctext.Format(f.Path) != "" {
		held = min(MaxFile, held+MaxFile)
	}
	if err := memory.Acquire(ctx, held); err != nil {
		return nil, nil, 0, buf, err
	}
	defer memory.Release(held)
	data, err := r.src.Read(ctx, f, buf)
	if err != nil {
		return nil, nil, 0, buf, err
	}
	if cap(data) <= 1<<20 {
		buf = data[:0]
	} else {
		buf = nil
	}
	text, places, state = wordsIn(f.Path, data)
	return text, places, state, buf, nil
}

// fail keeps the first error.
func (r *ranking) fail(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.err = cmp.Or(r.err, err)
}

// worker weighs one file after another.
type worker struct {
	*ranking
	view   *view
	glob   *regexp.Regexp
	now    uint32
	tally  *tally
	words  reader
	counts []uint32
	buf    []byte
	later  []File // to be read once all files are dealt out
	// what the index does not hold and had to be read
	unknown      int
	unknownBytes int64
}

// work weighs batches of files until there are no more.
func (w *worker) work(ctx context.Context, todo <-chan []File, done chan<- []File) {
	for batch := range todo {
		for _, f := range batch {
			if ctx.Err() == nil && (w.glob == nil || w.glob.MatchString(f.Path)) {
				w.weigh(ctx, f)
			}
		}
		done <- batch[:0]
	}
}

// weigh counts a file from the index if it can, and else leaves it for later.
func (w *worker) weigh(ctx context.Context, f File) {
	clear(w.counts)
	text := w.counts[:w.q.width()]
	var length uint32
	var state byte
	known, guess := false, false
	if f.Size > MaxFile {
		state, known = stateUnread, true
	} else if cid, ok := parseCID(f.CID); ok && w.view != nil {
		cid = keyFor(cid, f.Path)
		var held bool
		if length, state, known, held, guess = w.view.look(w.q, cid, text, w.now); !held {
			w.unknown++
			w.unknownBytes += f.Size
		}
	}
	if known {
		w.count(f, length, state, guess)
	} else if len(w.later) < maxLater {
		w.later = append(w.later, f)
	} else {
		w.read(ctx, f)
	}
}

// read counts a file by reading it.
func (w *worker) read(ctx context.Context, f File) {
	if w.room != nil {
		n := min(f.Size, batchBytes)
		if err := w.room.Acquire(ctx, n); err != nil {
			w.fail(err)
			return
		}
		defer w.room.Release(n)
	}
	if time.Now().After(w.deadline) {
		w.late.Store(true)
		return
	}
	data, _, state, buf, err := w.text(ctx, f, w.buf)
	w.buf = buf
	if err != nil {
		// Purged since the listing. It is no longer there to be found.
		if api.CodeOf(err) != api.CodeNotFound {
			w.fail(err)
		}
		return
	}
	clear(w.counts)
	length := uint32(0)
	if state&stateWords != 0 {
		length = w.words.count(data, w.counts[:w.q.width()])
	}
	w.count(f, length, state, false)
}

// count adds a file whose text is counted.
func (w *worker) count(f File, length uint32, state byte, guess bool) {
	w.words.buf = append(w.words.buf[:0], f.Path...)
	counts := w.counts[w.q.width():]
	w.words.count(w.words.buf, counts)
	// The dot joins UserProfile.tsx into userprofiletsx. Keep the joined
	// stem too, without counting its individual parts or phrases twice.
	if ext := path.Ext(f.Path); len(ext) > 1 && wordStarts([]byte(ext[1:])) {
		base := w.words.buf[len(f.Path)-len(path.Base(f.Path)) : len(f.Path)-len(ext)]
		w.words.cutter.cut(base, func(word wordAt) {
			if word.kind == joined && word.end == len(base) {
				if i := slices.Index(w.q.terms, word.term); i >= 0 && counts[i] == 0 {
					counts[i]++
				}
			}
		})
	}
	w.tally.add(f, w.counts, length, state, guess)
}

// Search returns the files that best answer a query of words. It reflects every
// commit made before it started, and like Grep it may go on using src.
func (x *Index) Search(ctx context.Context, src Source, opt api.SearchOptions) (api.SearchPage, error) {
	q, err := parse(opt.Query)
	if err != nil {
		return api.SearchPage{}, err
	}
	var glob *regexp.Regexp
	if opt.Glob != "" {
		if glob, err = names.Glob(opt.Glob); err != nil {
			return api.SearchPage{}, err
		}
	}
	if opt.Folder != "" {
		if opt.Folder, err = names.Clean(opt.Folder); err != nil {
			return api.SearchPage{}, err
		}
	}
	limit := opt.Limit
	if limit <= 0 {
		limit = defaultHits
	}
	limit = min(limit, api.MaxHits)

	if err := x.ready(ctx); err != nil {
		return api.SearchPage{}, err
	}
	r := &ranking{x: x, src: src, q: q, deadline: time.Now().Add(searchBudget), all: newTally(q)}
	if readsAhead(src) > 0 {
		r.room = semaphore.NewWeighted(batchBytes)
	}
	if err := r.weighAll(ctx, opt.Folder, glob); err != nil {
		return api.SearchPage{}, err
	}
	weight := r.all.weigh(strings.TrimSpace(opt.Query))
	top, total, more := r.best(ctx, limit)
	page := api.SearchPage{Hits: make([]api.Hit, len(top)), Total: total, More: more, Unread: r.all.unread, Complete: !r.late.Load()}
	var wg sync.WaitGroup
	slots := make(chan struct{}, min(runtime.GOMAXPROCS(0), 8))
	for i, m := range top {
		page.Hits[i] = api.Hit{Path: m.file.Path, ID: m.file.ID, Rev: m.file.Rev, Score: m.score}
		if m.state&stateWords == 0 {
			continue
		}
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			text, places, state, _, err := r.text(ctx, m.file, nil)
			if err != nil {
				if api.CodeOf(err) != api.CodeNotFound {
					r.fail(err)
				}
				return
			}
			if state&stateWords != 0 {
				page.Hits[i].Format = doctext.Format(m.file.Path)
				page.Hits[i].Lines = q.lines(text, places, weight)
			}
		}()
	}
	wg.Wait()
	if err := cmp.Or(ctx.Err(), r.err); err != nil {
		return api.SearchPage{}, err
	}
	return page, nil
}

// firstRun returns the files that one worker reads next. Small ones that follow
// one another are often stored side by side, and then read faster by one.
func firstRun(files []File) []File {
	n, size := 0, int64(0)
	for n < min(len(files), batchFiles) && size < api.MaxInline {
		size += files[n].Size
		n++
	}
	return files[:n]
}

// weighAll counts every file of the source. The files are dealt out in batches, as
// there may be a million.
func (r *ranking) weighAll(ctx context.Context, folder string, glob *regexp.Regexp) error {
	view := r.x.view(r.q)
	var now uint32
	if r.x != nil {
		now = r.x.now()
	}
	workers := make([]*worker, min(runtime.GOMAXPROCS(0), 8))
	todo := make(chan []File, len(workers))
	done := make(chan []File, 4*len(workers))
	for range cap(done) {
		done <- nil
	}
	var wg sync.WaitGroup
	for i := range workers {
		w := &worker{ranking: r, view: view, glob: glob, now: now, tally: newTally(r.q), words: reader{q: r.q}, counts: make([]uint32, 2*r.q.width())}
		workers[i] = w
		wg.Add(1)
		go func() {
			defer wg.Done()
			w.work(ctx, todo, done)
		}()
	}
	stopped := sync.OnceFunc(func() {
		close(todo)
		wg.Wait()
	})
	defer stopped()

	batch := <-done
	for f, err := range r.src.Files(ctx, folder, "") {
		if err != nil {
			return cmp.Or(ctx.Err(), err)
		}
		if batch = append(batch, f); len(batch) == batchFiles*4 {
			todo <- batch
			batch = <-done
		}
	}
	todo <- batch
	stopped()
	// The workers share what has to be read, as all of a small drive is one batch.
	var later []File
	for _, w := range workers {
		later = append(later, w.later...)
	}
	var dealing sync.Mutex
	for _, w := range workers[:min(len(workers), len(later))] {
		wg.Go(func() {
			for ctx.Err() == nil {
				dealing.Lock()
				run := firstRun(later)
				later = later[len(run):]
				dealing.Unlock()
				if len(run) == 0 {
					return
				}
				for _, f := range run {
					w.read(ctx, f)
				}
			}
		})
	}
	wg.Wait()
	unknown, bytes := 0, int64(0)
	for _, w := range workers {
		r.all.merge(w.tally)
		unknown, bytes = unknown+w.unknown, bytes+w.unknownBytes
	}
	if r.x != nil && r.x.limits.worth(unknown, bytes) {
		r.x.Warm(r.src)
	}
	return cmp.Or(ctx.Err(), r.err)
}
