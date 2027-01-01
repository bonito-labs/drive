package search

// A segment is one immutable file:
//
//	header    magic, version, document count
//	documents cid (32 bytes), state (1 byte) and number of words (4) each
//	postings  for each key, the gaps between its document numbers as varints
//	words     their postings (see wordseg.go)
//	dictionary key, document count, offset and length of postings, sorted
//	words     their dictionary
//	footer    length of postings, key count, length of word postings and of
//	          their dictionary, word count, CRC-32C of all that came before

import (
	"bufio"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"io"
	"math/bits"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
)

const (
	magic     = "bonitosg"
	version   = 6
	headSize  = 16
	docSize   = 37
	entrySize = 16
	footSize  = 36
	stride    = 64      // one dictionary key in this many is kept in memory
	enough    = 8       // so few candidates are cheaper to read than to narrow
	mergeMost = 2 << 30 // postings offsets are 32 bits
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

var errDamaged = errors.New("search: damaged index segment")

type segment struct {
	path         string
	file         *os.File
	size         int64
	docs         int
	postings     int64 // length
	trigrams     int
	sparse       []gram
	wordPostings int64
	wordDict     int64 // length
	blocks       []wordBlock
	state        []byte
	words        []uint32         // how many each document has
	keys         map[key]uint32   // the number of each document
	seen         []*atomic.Uint32 // when each document was last looked up
	refs         int              // readers; guarded by Index.mu
	retired      bool
	removeOnDrop bool
}

func (s *segment) retire(remove bool) {
	s.retired, s.removeOnDrop = true, remove
	s.drop()
}

// drop closes a retired segment once nobody reads it.
func (s *segment) drop() {
	if !s.retired || s.refs > 0 || s.file == nil {
		return
	}
	s.file.Close()
	s.file = nil
	if s.removeOnDrop {
		os.Remove(s.path)
	}
}

func segmentFile(seq uint64) string { return fmt.Sprintf("%016x.seg", seq) }

// segmentName reports whether a file is one the index made, and whether it was
// left half written.
func segmentName(name string) (seq uint64, half, ours bool) {
	name, half = strings.CutSuffix(name, ".tmp")
	number, ok := strings.CutSuffix(name, ".seg")
	if !ok || len(number) != 16 {
		return 0, false, false
	}
	seq, err := strconv.ParseUint(number, 16, 64)
	return seq, half, err == nil
}

func tableKey(table []byte, doc int) key { return key(table[doc*docSize:]) }

// loadSegment opens a segment and checks all of it. It also returns the
// document table.
func loadSegment(path string) (*segment, []byte, error) {
	return loadSegmentUntil(context.Background(), path)
}

func loadSegmentUntil(ctx context.Context, path string) (*segment, []byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	s := &segment{path: path, file: file}
	table, err := s.load(ctx)
	if err != nil {
		file.Close()
		return nil, nil, err
	}
	return s, table, nil
}

// untilDone ends a long read when its context does. On one core it also lets
// waiting requests go first, which could otherwise take 10 ms each time.
type untilDone struct {
	ctx context.Context
	io.Reader
}

func (r untilDone) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	runtime.Gosched()
	return r.Reader.Read(p)
}

func (s *segment) load(ctx context.Context) ([]byte, error) {
	info, err := s.file.Stat()
	if err != nil {
		return nil, err
	}
	s.size = info.Size()
	var head [headSize]byte
	var foot [footSize]byte
	if s.size < headSize+footSize {
		return nil, errDamaged
	}
	if _, err := s.file.ReadAt(head[:], 0); err != nil {
		return nil, err
	}
	if _, err := s.file.ReadAt(foot[:], s.size-footSize); err != nil {
		return nil, err
	}
	docs := int64(binary.LittleEndian.Uint32(head[12:]))
	postings := binary.LittleEndian.Uint64(foot[0:])
	trigrams := int64(binary.LittleEndian.Uint32(foot[8:]))
	wordPostings := binary.LittleEndian.Uint64(foot[12:])
	wordDict := binary.LittleEndian.Uint64(foot[20:])
	words := int64(binary.LittleEndian.Uint32(foot[28:]))
	v := binary.LittleEndian.Uint32(head[8:])
	if string(head[:8]) != magic || v < 4 || v > version ||
		postings > uint64(s.size) || wordPostings > uint64(s.size) || wordDict > uint64(s.size) || words > int64(wordDict) ||
		headSize+docs*docSize+int64(postings)+trigrams*entrySize+int64(wordPostings+wordDict)+footSize != s.size {
		return nil, errDamaged
	}
	s.docs, s.postings, s.trigrams = int(docs), int64(postings), int(trigrams)
	s.wordPostings, s.wordDict = int64(wordPostings), int64(wordDict)

	sum := crc32.New(castagnoli)
	in := bufio.NewReaderSize(io.TeeReader(untilDone{ctx, io.NewSectionReader(s.file, 0, s.size-4)}, sum), 256<<10)
	if _, err := in.Discard(headSize); err != nil {
		return nil, err
	}
	table := make([]byte, s.docs*docSize)
	if _, err := io.ReadFull(in, table); err != nil {
		return nil, err
	}
	if _, err := io.CopyN(io.Discard, in, s.postings+s.wordPostings); err != nil {
		return nil, err
	}
	s.sparse = make([]gram, 0, (s.trigrams+stride-1)/stride)
	var offset int64
	last := -1
	var b [entrySize]byte
	for i := range s.trigrams {
		if _, err := io.ReadFull(in, b[:]); err != nil {
			return nil, err
		}
		e := readEntry(b[:])
		if int(e.gram) <= last || e.gram >= keyLimit || e.count == 0 || int(e.count) > s.docs ||
			int64(e.offset) != offset || e.length < e.count {
			return nil, errDamaged
		}
		last, offset = int(e.gram), offset+int64(e.length)
		if i%stride == 0 {
			s.sparse = append(s.sparse, e.gram)
		}
	}
	blocks, err := checkWords(bufio.NewReader(io.LimitReader(in, s.wordDict)), int(words), s.docs, s.wordPostings)
	if err != nil {
		return nil, err
	}
	if _, err := io.Copy(io.Discard, in); err != nil {
		return nil, err
	}
	if offset != s.postings || sum.Sum32() != binary.LittleEndian.Uint32(foot[32:]) {
		return nil, errDamaged
	}
	s.blocks = blocks
	s.state, s.words = make([]byte, s.docs), make([]uint32, s.docs)
	s.seen = make([]*atomic.Uint32, s.docs)
	s.keys = make(map[key]uint32, s.docs)
	for i := range s.docs {
		s.seen[i] = new(atomic.Uint32)
		if s.state[i] = table[i*docSize+32]; s.state[i] >= 2*stateUnread {
			return nil, errDamaged
		}
		// Version 4 could give non-UTF-8 text the state of a binary copy.
		// Version 6 changed the hashes of joined numbers and long words.
		// Rebuild old word postings on demand, retaining non-word entries.
		if (v == 4 && s.state[i] == 0) || (v < 6 && s.state[i]&stateWords != 0) {
			continue
		}
		s.keys[tableKey(table, i)] = uint32(i)
		s.words[i] = binary.LittleEndian.Uint32(table[i*docSize+33:])
	}
	return table, nil
}

type entry struct {
	gram                  gram
	count, offset, length uint32
}

func readEntry(b []byte) entry {
	le := binary.LittleEndian
	return entry{gram(le.Uint32(b)), le.Uint32(b[4:]), le.Uint32(b[8:]), le.Uint32(b[12:])}
}

func (s *segment) postingsAt() int64     { return headSize + int64(s.docs)*docSize }
func (s *segment) wordPostingsAt() int64 { return s.postingsAt() + s.postings }
func (s *segment) dictionaryAt() int64   { return s.wordPostingsAt() + s.wordPostings }
func (s *segment) wordDictAt() int64     { return s.dictionaryAt() + int64(s.trigrams)*entrySize }

func (s *segment) find(t gram) (entry, bool, error) {
	i, found := slices.BinarySearch(s.sparse, t)
	if !found {
		i--
	}
	if i < 0 {
		return entry{}, false, nil
	}
	var buf [stride * entrySize]byte
	block := buf[:min(stride, s.trigrams-i*stride)*entrySize]
	if _, err := s.file.ReadAt(block, s.dictionaryAt()+int64(i*stride*entrySize)); err != nil {
		return entry{}, false, err
	}
	for ; len(block) > 0; block = block[entrySize:] {
		if e := readEntry(block); e.gram >= t {
			return e, e.gram == t, nil
		}
	}
	return entry{}, false, nil
}

// decode calls add with each document of a posting list, in order. It reports
// false for a list that no segment of docs documents can hold.
func decode(list []byte, count, docs int, add func(doc uint32)) bool {
	doc := -1
	for ; len(list) > 0; count-- {
		gap, n := binary.Uvarint(list)
		if n <= 0 || gap == 0 || gap > uint64(docs-1-doc) {
			return false
		}
		list = list[n:]
		doc += int(gap)
		add(uint32(doc))
	}
	return count == 0
}

type bitset []uint64

func (b bitset) set(i uint32)      { b[i/64] |= 1 << (i % 64) }
func (b bitset) has(i uint32) bool { return b[i/64]&(1<<(i%64)) != 0 }

func (b bitset) few() bool {
	n := 0
	for _, w := range b {
		n += bits.OnesCount64(w)
	}
	return n <= enough
}

// narrow keeps in b what is also in other. A nil bitset holds everything.
func narrow(b, other bitset) bitset {
	if b == nil {
		return other
	}
	for i := range b {
		b[i] &= other[i]
	}
	return b
}

// match returns the documents that may satisfy q, or nil for all of them.
func (s *segment) match(q query) (bitset, error) {
	none := func() bitset { return make(bitset, (s.docs+63)/64) }
	entries := make([]entry, len(q.all))
	for i, t := range q.all {
		e, ok, err := s.find(t)
		if err != nil || !ok {
			return none(), err
		}
		entries[i] = e
	}
	// The rarest first.
	slices.SortFunc(entries, func(a, b entry) int { return cmp.Compare(a.count, b.count) })
	var may bitset
	var list []byte
	for _, e := range entries {
		if int(e.count) == s.docs {
			break // The remaining keys occur in every document.
		}
		if may != nil && may.few() {
			return may, nil
		}
		list = slices.Grow(list[:0], int(e.length))[:e.length]
		if _, err := s.file.ReadAt(list, s.postingsAt()+int64(e.offset)); err != nil {
			return nil, err
		}
		set := none()
		if !decode(list, int(e.count), s.docs, set.set) {
			return nil, errDamaged
		}
		may = narrow(may, set)
	}
	for _, group := range q.any {
		if may != nil && may.few() {
			break
		}
		union, all := none(), false
		for _, member := range group {
			set, err := s.match(member)
			if err != nil {
				return nil, err
			}
			if all = set == nil; all {
				break
			}
			for i := range union {
				union[i] |= set[i]
			}
		}
		if !all {
			may = narrow(may, union)
		}
	}
	return may, nil
}

// writer makes a segment file under a temporary name.
type writer struct {
	path     string
	file     *os.File
	sum      hash.Hash32
	out      *bufio.Writer
	dict     []byte
	postings uint64
	noSync   bool

	docs         int
	wordDict     []byte
	wordPostings uint64
	wordCount    int
	lastWord     uint64
	list         []byte
}

func newWriter(dir string, seq uint64, table []byte, noSync bool) (*writer, error) {
	path := filepath.Join(dir, segmentFile(seq))
	file, err := os.OpenFile(path+".tmp", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	w := &writer{path: path, file: file, sum: crc32.New(castagnoli), noSync: noSync, docs: len(table) / docSize}
	w.out = bufio.NewWriterSize(io.MultiWriter(file, w.sum), 256<<10)
	head := binary.LittleEndian.AppendUint32([]byte(magic), version)
	w.out.Write(binary.LittleEndian.AppendUint32(head, uint32(w.docs)))
	w.out.Write(table)
	return w, nil
}

// add writes the postings of the next key.
func (w *writer) add(t gram, count int, list []byte) {
	le := binary.LittleEndian
	w.dict = le.AppendUint32(w.dict, uint32(t))
	w.dict = le.AppendUint32(w.dict, uint32(count))
	w.dict = le.AppendUint32(w.dict, uint32(w.postings))
	w.dict = le.AppendUint32(w.dict, uint32(len(list)))
	w.postings += uint64(len(list))
	w.out.Write(list) // the first error stays until Flush
}

func (w *writer) finish() error {
	defer os.Remove(w.path + ".tmp")
	defer w.file.Close()
	le := binary.LittleEndian
	w.out.Write(w.dict)
	w.out.Write(w.wordDict)
	foot := le.AppendUint32(le.AppendUint64(nil, w.postings), uint32(len(w.dict)/entrySize))
	foot = le.AppendUint64(le.AppendUint64(foot, w.wordPostings), uint64(len(w.wordDict)))
	w.out.Write(le.AppendUint32(foot, uint32(w.wordCount)))
	if err := w.out.Flush(); err != nil {
		return err
	}
	if _, err := w.file.Write(le.AppendUint32(nil, w.sum.Sum32())); err != nil {
		return err
	}
	if !w.noSync {
		if err := w.file.Sync(); err != nil {
			return err
		}
	}
	if err := w.file.Close(); err != nil {
		return err
	}
	return os.Rename(w.path+".tmp", w.path)
}

func (w *writer) abort() {
	w.file.Close()
	os.Remove(w.path + ".tmp")
}

// startMerge is called with x.mu held.
func (x *Index) startMerge() {
	if x.closed || x.merging || len(x.pick()) == 0 {
		return
	}
	x.merging = true
	x.wg.Add(1)
	go x.merge()
}

// pick returns the segments to merge: the smallest, and those of about their
// size. It is called with x.mu held.
func (x *Index) pick() []*segment {
	segs := slices.Clone(x.cur.Load().segs)
	if len(segs) <= x.limits.segments {
		return nil
	}
	slices.SortFunc(segs, func(a, b *segment) int { return cmp.Compare(a.size, b.size) })
	least := max(len(segs)-x.limits.segments+1, min(4, len(segs)))
	n, total := 0, int64(0)
	for n < len(segs) {
		size := segs[n].size
		if total+size > mergeMost || n >= least && size > total {
			break
		}
		n, total = n+1, total+size
	}
	if n < 2 {
		return nil
	}
	return segs[:n]
}

func (x *Index) merge() {
	defer x.wg.Done()
	for {
		x.mu.Lock()
		picked := x.pick()
		if x.closed || len(picked) == 0 {
			x.merging = false
			x.mu.Unlock()
			return
		}
		x.mu.Unlock()
		if err := x.mergeSegments(picked); err != nil {
			x.mu.Lock()
			x.merging = false
			if !errors.Is(err, context.Canceled) {
				x.lastErr = err
			}
			x.mu.Unlock()
			return
		}
	}
}

// source reads one input of a merge from front to back.
type source struct {
	seg        *segment
	table      []byte
	renumber   []int // new document number, or -1 to drop
	dict, list *bufio.Reader
	left       int
	next       entry
	done       bool

	words    wordStream
	wordList *bufio.Reader
	word     wordEntry
	wordDone bool
}

func (in *source) advance() error {
	if in.left == 0 {
		in.done = true
		return nil
	}
	var b [entrySize]byte
	if _, err := io.ReadFull(in.dict, b[:]); err != nil {
		return err
	}
	in.left--
	in.next = readEntry(b[:])
	return nil
}

func (in *source) advanceWord() error {
	e, _, err := in.words.next()
	if err == io.EOF {
		in.wordDone = true
		return nil
	}
	in.word = e
	return err
}

// mergeSegments writes the live documents of some segments as one. Only this
// goroutine removes segments, so those picked stay while it works.
func (x *Index) mergeSegments(picked []*segment) error {
	st := x.acquire()
	defer x.release(st)

	var inputs []*source
	var table []byte
	var seen []*atomic.Uint32
	var dropped []key
	now := x.now()
	for _, s := range picked {
		in := &source{seg: s}
		inputs = append(inputs, in)
		// Check again, so that damage since Open is not copied under a new checksum.
		checked, docs, err := loadSegment(s.path)
		if err != nil {
			x.fail(fmt.Errorf("%s: %w", s.path, err))
			x.replace(picked[len(inputs)-1:len(inputs)], nil)
			return nil
		}
		checked.file.Close()
		in.renumber = make([]int, s.docs)
		latest := x.cur.Load()
		for d := range s.docs {
			in.renumber[d] = -1
			at, doc, ok := latest.find(tableKey(docs, d))
			if last := s.seen[d].Load(); ok && latest.segs[at] == s && int(doc) == d && int(now)-int(last) <= x.limits.idle {
				in.renumber[d] = len(seen)
				seen = append(seen, s.seen[d])
				table = append(table, docs[d*docSize:(d+1)*docSize]...)
			} else {
				dropped = append(dropped, tableKey(docs, d))
			}
		}
		in.left = s.trigrams
		in.dict = bufio.NewReaderSize(io.NewSectionReader(s.file, s.dictionaryAt(), int64(s.trigrams*entrySize)), 64<<10)
		in.list = bufio.NewReaderSize(io.NewSectionReader(s.file, s.postingsAt(), s.postings), 256<<10)
		if err := in.advance(); err != nil {
			return err
		}
		in.words.in = bufio.NewReaderSize(io.NewSectionReader(s.file, s.wordDictAt(), s.wordDict), 64<<10)
		in.wordList = bufio.NewReaderSize(io.NewSectionReader(s.file, s.wordPostingsAt(), s.wordPostings), 256<<10)
		if err := in.advanceWord(); err != nil {
			return err
		}
	}
	if len(seen) == 0 {
		x.replace(picked, nil)
		x.dropText(dropped)
		return nil
	}

	w, err := newWriter(x.dir, x.seq.Add(1), table, x.limits.noSync)
	if err != nil {
		return err
	}
	var list, out []byte
	for n := 0; ; n++ {
		t, more := gram(0), false
		for _, in := range inputs {
			if !in.done && (!more || in.next.gram < t) {
				t, more = in.next.gram, true
			}
		}
		if !more {
			break
		}
		if n%1024 == 0 && x.ctx.Err() != nil {
			w.abort()
			return x.ctx.Err()
		}
		out = out[:0]
		count, last := 0, -1
		for _, in := range inputs {
			if in.done || in.next.gram != t {
				continue
			}
			list = slices.Grow(list[:0], int(in.next.length))[:in.next.length]
			_, err := io.ReadFull(in.list, list)
			ok := err == nil && decode(list, int(in.next.count), in.seg.docs, func(d uint32) {
				if doc := in.renumber[d]; doc >= 0 {
					out = binary.AppendUvarint(out, uint64(doc-last))
					last = doc
					count++
				}
			})
			if err == nil && !ok {
				err = errDamaged
			}
			if err == nil {
				err = in.advance()
			}
			if err != nil {
				w.abort()
				return err
			}
		}
		if count > 0 {
			w.add(t, count, out)
		}
	}
	if err := x.mergeWords(w, inputs); err != nil {
		w.abort()
		return err
	}
	if err := w.finish(); err != nil {
		return err
	}
	merged, _, err := loadSegment(w.path)
	if err != nil {
		os.Remove(w.path)
		return err
	}
	// Searches using the old segments can still touch retained documents.
	merged.seen = seen
	x.replace(picked, merged)
	x.dropText(dropped)
	return nil
}

// mergeWords writes the word postings of the documents that stay.
func (x *Index) mergeWords(w *writer, inputs []*source) error {
	var list []byte
	var docs, tfs []uint32
	for n := 0; ; n++ {
		hash, more := uint64(0), false
		for _, in := range inputs {
			if !in.wordDone && (!more || in.word.hash < hash) {
				hash, more = in.word.hash, true
			}
		}
		if !more {
			return nil
		}
		if n%1024 == 0 && x.ctx.Err() != nil {
			return x.ctx.Err()
		}
		docs, tfs = docs[:0], tfs[:0]
		for _, in := range inputs {
			if in.wordDone || in.word.hash != hash {
				continue
			}
			keep := func(d, tf uint32) {
				if doc := in.renumber[d]; doc >= 0 {
					docs, tfs = append(docs, uint32(doc)), append(tfs, tf)
				}
			}
			ok := false
			if in.word.one != nil {
				ok = decodeOne(in.word.one, in.seg.docs, keep)
			} else {
				list = slices.Grow(list[:0], in.word.length)[:in.word.length]
				if _, err := io.ReadFull(in.wordList, list); err != nil {
					return err
				}
				ok = decodeList(list, in.word.count, in.seg.docs, keep)
			}
			if !ok {
				return errDamaged
			}
			if err := in.advanceWord(); err != nil {
				return err
			}
		}
		if len(docs) > 0 {
			w.words(hash, docs, tfs)
		}
	}
}

// replace swaps the inputs of a merge for its result, which may be nil.
func (x *Index) replace(inputs []*segment, merged *segment) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.closed {
		if merged != nil {
			merged.retire(true)
		}
		return
	}
	var add []*segment
	if merged != nil {
		add = []*segment{merged}
	}
	x.cur.Store(x.cur.Load().with(inputs, add...))
	for _, s := range inputs {
		s.retire(true)
	}
}
