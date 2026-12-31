package search

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"iter"
	"os"
	"slices"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/doctext"
)

var errClosed = errors.New("search: the index is closed")

// Add reads and indexes the files whose content the index does not know, except
// those longer than MaxFile. A file that cannot be read is left out, and Stats
// tells why. It returns how many it added.
func (x *Index) Add(ctx context.Context, src Source, files iter.Seq2[File, error]) (added int, err error) {
	if x == nil {
		return 0, nil
	}
	if err := x.ready(ctx); err != nil {
		return 0, err
	}
	x.mu.Lock()
	if x.closed {
		x.mu.Unlock()
		return 0, errClosed
	}
	x.wg.Add(1)
	x.mu.Unlock()
	defer x.wg.Done()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	defer context.AfterFunc(x.ctx, stop)()

	b := newBuilder()
	flush := func() error {
		n, err := x.write(b)
		added += n
		if err != nil {
			x.fail(err)
		}
		return err
	}
	most, read := max(1, readsAhead(src)), src.Read
	if s, ok := src.(slowSource); ok {
		read = s.ReadLater
	}
	var ahead []*reading // in the order of files
	var held int64
	var spare [][]byte
	// take waits for the first read, adds it, and writes the segment once it is full.
	take := func() error {
		r := ahead[0]
		<-r.done
		ahead = ahead[1:]
		f, text, err := r.file, r.text, r.err
		// A wrong read would be believed for good, so the content is checked against its name.
		if err == nil && (ctx.Err() != nil || int64(len(text)) != f.Size || contentID(text) != f.CID) {
			err = fmt.Errorf("search: %s did not read as its content id says", f.Path)
		}
		if err == nil {
			words, places, state := wordsIn(f.Path, text)
			if state&stateWords != 0 && doctext.Format(f.Path) != "" {
				x.keepText(key(r.cid[:]), words, places)
			}
			b.add(r.cid, text, words, state)
			if cap(text) <= 1<<20 {
				spare = append(spare, text[:0])
			}
		}
		held -= f.Size
		memory.Release(f.Size)
		if err != nil && ctx.Err() == nil && api.CodeOf(err) != api.CodeNotFound {
			x.fail(err)
		}
		if b.docs() >= x.limits.docs || b.text >= x.limits.text || len(b.pairs) >= x.limits.pairs || len(b.words) >= x.limits.pairs {
			return flush()
		}
		return nil
	}
	defer func() {
		stop()
		for _, r := range ahead {
			<-r.done
			memory.Release(r.file.Size)
		}
	}()
	var ended error
	for f, err := range files {
		if ended = cmp.Or(err, ctx.Err()); ended != nil {
			break
		}
		cid, ok := parseCID(f.CID)
		if !ok || f.Size > MaxFile {
			continue
		}
		cid = keyFor(cid, f.Path)
		for slices.ContainsFunc(ahead, func(r *reading) bool { return r.cid == cid }) {
			if err := take(); err != nil {
				return added, err
			}
		}
		k := key(cid[:])
		st := x.cur.Load()
		if at, doc, ok := st.find(k); ok {
			touch(st.segs[at].seen, doc, x.now())
			continue
		}
		if b.keys[k] {
			continue
		}
		// Waiting for memory while holding some could block two builds for good.
		for len(ahead) > 0 && (len(ahead) >= most || held+f.Size > aheadBytes || !memory.TryAcquire(f.Size)) {
			if err := take(); err != nil {
				return added, err
			}
		}
		if len(ahead) == 0 {
			if ended = memory.Acquire(ctx, f.Size); ended != nil {
				break
			}
		}
		held += f.Size
		r := &reading{file: f, cid: cid, done: make(chan struct{})}
		if n := len(spare); n > 0 {
			r.text, spare = spare[n-1], spare[:n-1]
		}
		ahead = append(ahead, r)
		if most == 1 {
			r.read(ctx, read)
		} else {
			go r.read(ctx, read)
		}
	}
	for len(ahead) > 0 {
		if err := take(); err != nil {
			return added, err
		}
	}
	return added, errors.Join(cmp.Or(ended, ctx.Err()), flush())
}

// reading is a file on its way into the index.
type reading struct {
	file File
	cid  [32]byte
	done chan struct{}
	text []byte // before done is closed, a buffer to use
	err  error
}

func (r *reading) read(ctx context.Context, read func(context.Context, File, []byte) ([]byte, error)) {
	defer close(r.done)
	r.text, r.err = read(ctx, r.file, r.text)
}

func contentID(data []byte) string {
	size := int64(len(data))
	var blocks []string
	for len(data) > 0 {
		n := min(len(data), api.BlockSize)
		blocks = append(blocks, api.HashBlock(data[:n]))
		data = data[n:]
	}
	return api.ContentID(size, blocks)
}

// builder gathers the documents of one segment.
type builder struct {
	keys  map[key]bool
	table []byte
	pairs []uint64 // trigram<<32 | document
	spare []uint64
	text  int
	had   []uint64 // one bit for each key, set while a document has it

	words, spareWords []wordPair
	cutter            cutter
	counter           counter
}

func newBuilder() *builder {
	return &builder{keys: map[key]bool{}}
}

func (b *builder) docs() int { return len(b.table) / docSize }

// add takes a document: its bytes, and the text whose words are searched.
func (b *builder) add(cid [32]byte, data, words []byte, state byte) {
	doc := uint64(b.docs())
	b.keys[key(cid[:])] = true
	b.table = append(b.table, cid[:]...)
	b.table = append(b.table, state)
	length := uint32(0)
	if state&stateWords != 0 {
		b.cutter.cut(words, func(w wordAt) {
			if w.kind == part {
				length++
			}
			b.counter.add(w.term)
		})
		b.words = b.counter.drain(b.words, uint32(doc))
		if state&stateText == 0 {
			b.text += len(words)
		}
	}
	b.table = binary.LittleEndian.AppendUint32(b.table, length)
	if state&stateText == 0 {
		return
	}
	b.text += len(data)
	if b.had == nil {
		b.had = make([]uint64, keyLimit/64)
	}
	from := len(b.pairs)
	b.pairs = appendKeys(b.pairs, b.had, data, doc)
	for _, p := range b.pairs[from:] {
		b.had[p>>38] = 0
	}
}

var lowerByte = func() (t [256]byte) {
	for i := range t {
		t[i] = byte(i)
	}
	copy(t[:], lowerASCII(nil, t[:]))
	return t
}()

// appendKeys appends once each key of a document.
func appendKeys(pairs, had []uint64, data []byte, doc uint64) []uint64 {
	pairs = appendTrigrams(pairs, had, data, doc)
	add := func(g gram) {
		if word, bit := &had[g>>6], uint64(1)<<(g&63); *word&bit == 0 {
			*word |= bit
			pairs = append(pairs, uint64(g)<<32|doc)
		}
	}
	eachShape(data, add)
	eachRun(data, add)
	return pairs
}

// appendTrigrams appends once each of what trigrams(fold(data)) returns, in no
// order and without sorting: had marks those seen.
func appendTrigrams(pairs, had []uint64, data []byte, doc uint64) []uint64 {
	if bytes.Contains(data, kelvin) || bytes.Contains(data, longS) {
		data = fold(data)
	}
	var t uint32
	run := 0
	for _, c := range data {
		if c == '\n' {
			run = 0
			continue
		}
		t = (t<<8 | uint32(lowerByte[c])) & 0xffffff
		if run++; run < 3 {
			continue
		}
		if word, bit := &had[t>>6], uint64(1)<<(t&63); *word&bit == 0 {
			*word |= bit
			pairs = append(pairs, uint64(t)<<32|doc)
		}
	}
	return pairs
}

// sortPairs orders pairs by key and keeps the order of documents, in two
// counting passes of 13 bits, as keys are under 1<<26.
func sortPairs(pairs, spare []uint64) (sorted, other []uint64) {
	spare = slices.Grow(spare[:0], len(pairs))[:len(pairs)]
	for _, shift := range []int{32, 45} {
		var at [1 << 13]int
		for _, p := range pairs {
			at[p>>shift&0x1fff]++
		}
		sum := 0
		for i, n := range at {
			at[i], sum = sum, sum+n
		}
		for _, p := range pairs {
			i := p >> shift & 0x1fff
			spare[at[i]] = p
			at[i]++
		}
		pairs, spare = spare, pairs
	}
	return pairs, spare
}

// write makes a segment of what b holds, publishes it and empties b.
func (x *Index) write(b *builder) (int, error) {
	if b.docs() == 0 || x.ctx.Err() != nil {
		return 0, nil
	}
	defer func() {
		clear(b.keys)
		b.table, b.pairs, b.words, b.text = b.table[:0], b.pairs[:0], b.words[:0], 0
	}()
	b.pairs, b.spare = sortPairs(b.pairs, b.spare)
	w, err := newWriter(x.dir, x.seq.Add(1), b.table, x.limits.noSync)
	if err != nil {
		return 0, err
	}
	var list []byte
	for i := 0; i < len(b.pairs); {
		t, last, count := b.pairs[i]>>32, -1, 0
		list = list[:0]
		for ; i < len(b.pairs) && b.pairs[i]>>32 == t; i++ {
			doc := int(uint32(b.pairs[i]))
			list = binary.AppendUvarint(list, uint64(doc-last))
			last = doc
			count++
		}
		w.add(gram(t), count, list)
	}
	b.words, b.spareWords = sortWords(b.words, b.spareWords)
	var docs, tfs []uint32
	for i := 0; i < len(b.words); {
		hash := b.words[i].hash
		docs, tfs = docs[:0], tfs[:0]
		for ; i < len(b.words) && b.words[i].hash == hash; i++ {
			docs, tfs = append(docs, b.words[i].doc), append(tfs, b.words[i].tf)
		}
		w.words(hash, docs, tfs)
	}
	if err := w.finish(); err != nil {
		return 0, err
	}
	s, _, err := loadSegment(w.path)
	if err != nil {
		os.Remove(w.path)
		return 0, err
	}
	return x.publish(s), nil
}

// publish makes a new segment known and returns how much of it is new. Content
// that another Add published first is found where it was.
func (x *Index) publish(s *segment) (added int) {
	now := x.now()
	for d := range s.docs {
		s.seen[d].Store(now)
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.closed {
		s.retire(false)
		return 0
	}
	st := x.cur.Load()
	for k := range s.keys {
		if _, _, ok := st.find(k); !ok {
			added++
		}
	}
	if added == 0 {
		s.retire(true)
		return 0
	}
	x.cur.Store(st.with(nil, s))
	x.startMerge()
	return added
}
