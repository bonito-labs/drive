package search

// The word dictionary of a segment is a run of blocks of wordStride entries in
// the order of their hashes. An entry is the step from the hash before it in its
// block, with a low bit for a word that one document has. Such a word's document
// is in the entry itself; the others give the number of documents and the
// length of their postings.
//
// Those postings are bits: for each document the step from the one before,
// less one, in Golomb-Rice form, then the count in Elias gamma form. Most
// counts are one and take one bit. The Rice parameter follows from how many of
// the segment's documents have the word, so it is not stored.

import (
	"bufio"
	"cmp"
	"encoding/binary"
	"io"
	"math/bits"
	"slices"
)

const wordStride = 64

type wordBlock struct {
	hash       uint64
	dict, post uint32
}

// wordPair is a word of a document and how often it is there.
type wordPair struct {
	hash    uint64
	doc, tf uint32
}

// riceBits is the parameter for a list of count documents out of docs.
func riceBits(count, docs int) int {
	return max(0, bits.Len(uint(docs*11/(16*count)))-1)
}

type bitWriter struct {
	out  []byte
	held uint64
	n    int
}

// put appends the n low bits of v, lowest first. n is at most 32.
func (b *bitWriter) put(v uint64, n int) {
	b.held |= v << b.n
	for b.n += n; b.n >= 8; b.n -= 8 {
		b.out = append(b.out, byte(b.held))
		b.held >>= 8
	}
}

// unary writes q ones and a zero.
func (b *bitWriter) unary(q int) {
	for ; q >= 32; q -= 32 {
		b.put(1<<32-1, 32)
	}
	b.put(1<<q-1, q+1)
}

func (b *bitWriter) end() []byte {
	if b.n > 0 {
		b.out = append(b.out, byte(b.held))
	}
	return b.out
}

// appendList encodes the documents of a word, which are in order.
func appendList(dst []byte, docs, tfs []uint32, total int) []byte {
	r := riceBits(len(docs), total)
	w, last := bitWriter{out: dst}, -1
	for i, d := range docs {
		gap := int(d) - last - 1
		last = int(d)
		w.unary(gap >> r)
		w.put(uint64(gap)&(1<<r-1), r)
		n := bits.Len32(tfs[i]) - 1
		w.unary(n)
		w.put(uint64(tfs[i])&(1<<n-1), n)
	}
	return w.end()
}

type bitReader struct {
	in   []byte
	held uint64
	n    int
}

func (b *bitReader) fill() {
	for b.n <= 56 && len(b.in) > 0 {
		b.held |= uint64(b.in[0]) << b.n
		b.in, b.n = b.in[1:], b.n+8
	}
}

func (b *bitReader) take(n int) (uint64, bool) {
	if b.n < n {
		if b.fill(); b.n < n {
			return 0, false
		}
	}
	v := b.held & (1<<n - 1)
	b.held, b.n = b.held>>n, b.n-n
	return v, true
}

// unary counts ones up to a zero, and gives up past most.
func (b *bitReader) unary(most int) (int, bool) {
	for q := 0; q <= most; {
		b.fill()
		ones := min(bits.TrailingZeros64(^b.held), b.n)
		q += ones
		if ones < b.n {
			b.held, b.n = b.held>>(ones+1), b.n-ones-1
			return q, q <= most
		}
		if b.n == 0 {
			break
		}
		b.held, b.n = 0, 0
	}
	return 0, false
}

// decodeList calls add with each document of a posting list, in order. It
// reports false for a list that no segment of docs documents can hold.
func decodeList(list []byte, count, docs int, add func(doc, tf uint32)) bool {
	if count <= 0 || count > docs {
		return false
	}
	r := riceBits(count, docs)
	in, doc := bitReader{in: list}, -1
	for range count {
		q, ok := in.unary(docs >> r)
		low, ok2 := in.take(r)
		n, ok3 := in.unary(31)
		rest, ok4 := in.take(n)
		if doc += q<<r + int(low) + 1; !ok || !ok2 || !ok3 || !ok4 || doc >= docs {
			return false
		}
		add(uint32(doc), uint32(1<<n|rest))
	}
	return len(in.in) == 0 && in.n < 8
}

// one is the posting of a word that a single document has.
func appendOne(dst []byte, doc, tf uint32) []byte {
	return binary.AppendUvarint(binary.AppendUvarint(dst, uint64(doc)), uint64(tf))
}

func decodeOne(b []byte, docs int, add func(doc, tf uint32)) bool {
	doc, n := binary.Uvarint(b)
	if n <= 0 || doc >= uint64(docs) {
		return false
	}
	tf, m := binary.Uvarint(b[n:])
	if m <= 0 || n+m != len(b) || tf == 0 || tf > 1<<32-1 {
		return false
	}
	add(uint32(doc), uint32(tf))
	return true
}

// words writes the postings of the next word, whose documents are in order.
func (w *writer) words(hash uint64, docs, tfs []uint32) {
	delta := hash
	if w.wordCount%wordStride != 0 {
		delta -= w.lastWord
	}
	w.lastWord = hash
	w.wordCount++
	if len(docs) == 1 {
		w.wordDict = binary.AppendUvarint(w.wordDict, delta<<1|1)
		w.wordDict = appendOne(w.wordDict, docs[0], tfs[0])
		return
	}
	w.list = appendList(w.list[:0], docs, tfs, w.docs)
	w.wordDict = binary.AppendUvarint(w.wordDict, delta<<1)
	w.wordDict = binary.AppendUvarint(w.wordDict, uint64(len(docs)))
	w.wordDict = binary.AppendUvarint(w.wordDict, uint64(len(w.list)))
	w.wordPostings += uint64(len(w.list))
	w.out.Write(w.list)
}

type wordEntry struct {
	hash uint64
	// one is the posting of a word that one document has, else nil.
	one           []byte
	count, length int
}

// The longest entry: three numbers of ten bytes.
const maxEntry = 30

// readWord reads the entry at the start of b, whose hash follows last, and
// returns how long it is.
func readWord(b []byte, last uint64) (e wordEntry, size int, ok bool) {
	rest := b
	next := func() uint64 {
		v, n := binary.Uvarint(rest)
		if n <= 0 {
			ok = false
			return 0
		}
		rest = rest[n:]
		return v
	}
	ok = true
	head := next()
	e.hash = last + head>>1
	if head&1 != 0 {
		from := len(b) - len(rest)
		next()
		next()
		e.one, e.count = b[from:len(b)-len(rest)], 1
	} else {
		count, length := next(), next()
		if count < 2 || count > 1<<31 || length == 0 || length > 1<<32-1 {
			ok = false
		}
		e.count, e.length = int(count), int(length)
	}
	return e, len(b) - len(rest), ok
}

// wordStream reads a dictionary from front to back.
type wordStream struct {
	in   *bufio.Reader
	n    int
	last uint64
}

// next returns the next entry, which holds until the call after it, or io.EOF.
func (s *wordStream) next() (wordEntry, int, error) {
	b, err := s.in.Peek(maxEntry)
	if len(b) == 0 {
		return wordEntry{}, 0, err
	}
	before := s.last
	if s.n%wordStride == 0 {
		before = 0
	}
	e, size, ok := readWord(b, before)
	if !ok {
		return wordEntry{}, 0, errDamaged
	}
	s.n, s.last = s.n+1, e.hash
	s.in.Discard(size) // it was peeked, so it is there
	return e, size, nil
}

// checkWords reads a whole dictionary and returns what finds a word in it.
func checkWords(in *bufio.Reader, count, docs int, postings int64) ([]wordBlock, error) {
	var blocks []wordBlock
	stream := wordStream{in: in}
	var last uint64
	var at, post int64
	for i := range count {
		e, size, err := stream.next()
		if err != nil {
			return nil, cmp.Or(err, errDamaged)
		}
		if i > 0 && e.hash <= last || e.count > docs || e.one != nil && !decodeOne(e.one, docs, func(_, _ uint32) {}) {
			return nil, errDamaged
		}
		if i%wordStride == 0 {
			blocks = append(blocks, wordBlock{e.hash, uint32(at), uint32(post)})
		}
		last, at, post = e.hash, at+int64(size), post+int64(e.length)
	}
	if _, err := in.Peek(1); err != io.EOF || post != postings {
		return nil, errDamaged
	}
	return blocks, nil
}

// postingsOf calls add with the documents that have a word.
func (s *segment) postingsOf(hash uint64, add func(doc, tf uint32)) error {
	i, found := slices.BinarySearchFunc(s.blocks, hash, func(b wordBlock, h uint64) int {
		switch {
		case b.hash < h:
			return -1
		case b.hash > h:
			return 1
		}
		return 0
	})
	if !found {
		i--
	}
	if i < 0 {
		return nil
	}
	at, end, post := int64(s.blocks[i].dict), s.wordDict, int64(s.blocks[i].post)
	if i+1 < len(s.blocks) {
		end = int64(s.blocks[i+1].dict)
	}
	block := make([]byte, end-at)
	if _, err := s.file.ReadAt(block, s.wordDictAt()+at); err != nil {
		return err
	}
	var last uint64
	for len(block) > 0 {
		e, size, ok := readWord(block, last)
		if !ok {
			return errDamaged
		}
		if e.hash > hash {
			return nil
		}
		if e.hash == hash {
			ok := false
			if e.one != nil {
				ok = decodeOne(e.one, s.docs, add)
			} else {
				list := make([]byte, e.length)
				if _, err := s.file.ReadAt(list, s.wordPostingsAt()+post); err != nil {
					return err
				}
				ok = decodeList(list, e.count, s.docs, add)
			}
			if !ok {
				return errDamaged
			}
			return nil
		}
		block, last, post = block[size:], e.hash, post+int64(e.length)
	}
	return nil
}

// sortWords orders pairs by hash and keeps the order of documents, in four
// counting passes of 12 bits.
func sortWords(pairs, spare []wordPair) (sorted, other []wordPair) {
	spare = slices.Grow(spare[:0], len(pairs))[:len(pairs)]
	for shift := 0; shift < 48; shift += 12 {
		var at [1 << 12]int
		for i := range pairs {
			at[pairs[i].hash>>shift&0xfff]++
		}
		sum := 0
		for i, n := range at {
			at[i], sum = sum, sum+n
		}
		for i := range pairs {
			d := pairs[i].hash >> shift & 0xfff
			spare[at[d]] = pairs[i]
			at[d]++
		}
		pairs, spare = spare, pairs
	}
	return pairs, spare
}

// counter counts the words of one document, in a table that is kept.
type counter struct {
	hashes []uint64 // 0 is empty; a word that hashes to it is kept as 1<<48
	counts []uint32
	used   []int
}

func (c *counter) add(hash uint64) {
	if 2*len(c.used) >= len(c.hashes) {
		c.grow()
	}
	key := hash | 1<<48
	mask := len(c.hashes) - 1
	for i := int(hash) & mask; ; i = (i + 1) & mask {
		switch c.hashes[i] {
		case key:
			c.counts[i]++
			return
		case 0:
			c.hashes[i], c.counts[i] = key, 1
			c.used = append(c.used, i)
			return
		}
	}
}

func (c *counter) grow() {
	old := *c
	size := max(1024, 2*len(c.hashes))
	c.hashes, c.counts, c.used = make([]uint64, size), make([]uint32, size), make([]int, 0, size/2)
	for _, at := range old.used {
		c.add(old.hashes[at] & (1<<48 - 1))
		for i := int(old.hashes[at]) & (size - 1); ; i = (i + 1) & (size - 1) {
			if c.hashes[i] == old.hashes[at] {
				c.counts[i] = old.counts[at]
				break
			}
		}
	}
}

// drain appends the pairs of the document and empties the table.
func (c *counter) drain(pairs []wordPair, doc uint32) []wordPair {
	for _, i := range c.used {
		pairs = append(pairs, wordPair{c.hashes[i] & (1<<48 - 1), doc, c.counts[i]})
		c.hashes[i] = 0
	}
	c.used = c.used[:0]
	return pairs
}
