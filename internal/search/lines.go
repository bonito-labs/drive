package search

// The lines of a hit that together show the most different words of a query,
// the rare ones before the common.

import (
	"bytes"
	"cmp"
	"math/bits"
	"slices"
	"sort"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/doctext"
)

// maxShown is the most bytes of a line that is shown.
const maxShown = 300

// lineBlock is how much of a text is cut into words at a time.
const lineBlock = 64 << 10

// blockEnd returns the end of the block that begins at from. It is the end of a
// line, as no word goes on past one.
func blockEnd(text []byte, from int) int {
	if len(text)-from <= lineBlock {
		return len(text)
	}
	i := bytes.IndexByte(text[from+lineBlock:], '\n')
	if i < 0 {
		return len(text)
	}
	return from + lineBlock + i + 1
}

// A mask has a bit for each term and, above them, for each phrase.
func (q *sought) marks() []uint64 {
	marks := make([]uint64, len(q.terms))
	for _, cl := range q.wanted {
		if cl.phrase >= 0 || cl.spare {
			continue
		}
		var all uint64
		for _, i := range cl.words {
			marks[i] |= 1 << i
			all |= 1 << i
		}
		// The joined name shows all of its words.
		if cl.whole >= 0 {
			marks[cl.whole] |= all | 1<<cl.whole
		}
	}
	return marks
}

type lineMark struct {
	mask              uint64
	number            int
	start, end, first int // bytes of the text; first is the word to show
	phraseEnd         int // when first begins a matched phrase
}

// lines picks up to api.MaxHitLines lines of a text, in order.
func (q *sought) lines(text []byte, places []doctext.Place, weight []float64) []api.HitLine {
	worth := func(mask uint64) (sum float64) {
		for ; mask != 0; mask &= mask - 1 {
			i := bits.TrailingZeros64(mask)
			if i >= maxTerms {
				i += len(q.terms) - maxTerms
			}
			sum += weight[i]
		}
		return sum
	}
	marks := q.marks()
	phrases := q.phraseReader(text)
	var ranges []phraseRange
	var every uint64
	for _, mask := range marks {
		every |= mask
	}
	for _, p := range phrases.wanted {
		every |= 1 << (maxTerms + p)
	}
	// Of the lines that show the same words only the first few can be picked.
	kept := map[uint64][]lineMark{}
	var cur lineMark
	flush := func() {
		if cur.mask != 0 && len(kept[cur.mask]) < api.MaxHitLines && len(kept) < 4096 {
			kept[cur.mask] = append(kept[cur.mask], cur)
		}
		cur.mask = 0
	}
	at := lineReader{text: text}
	mark := func(start int, mask uint64) {
		if cur.number == 0 || start >= cur.end+1 {
			flush()
			from, to := at.around(start)
			cur = lineMark{number: at.number(from), start: from, end: to, first: start}
		}
		cur.mask |= mask
		if cur.phraseEnd == 0 {
			if mask>>maxTerms != 0 {
				cur.first, cur.phraseEnd = start, min(cur.end, ranges[0].end)
			} else {
				cur.first = min(cur.first, max(start, cur.start))
			}
		}
	}
	var c cutter
	from := 0
	word := func(w wordAt) {
		w.start, w.end = w.start+from, w.end+from
		var mask uint64
		if i := slices.Index(q.terms, w.term); i >= 0 {
			mask = marks[i]
		}
		if w.kind == part {
			for len(ranges) > 0 && ranges[0].end <= w.start {
				ranges = ranges[1:]
			}
			for _, r := range ranges {
				if r.start > w.start {
					break
				}
				if w.start < r.end {
					mask |= 1 << (maxTerms + r.phrase)
				}
			}
		}
		if mask != 0 {
			mark(w.start, mask)
		}
	}
	// No later line is picked over enough lines that show every word.
	for from < len(text) && len(kept[every]) < api.MaxHitLines {
		to := blockEnd(text, from)
		ranges = phrases.through(to, ranges)
		c.cut(text[from:to], word)
		flush()
		from = to
	}

	var all []lineMark
	for _, some := range kept {
		all = append(all, some...)
	}
	slices.SortFunc(all, func(a, b lineMark) int { return cmp.Compare(a.number, b.number) })
	var picked []lineMark
	var shown uint64
	for len(picked) < api.MaxHitLines && len(all) > 0 {
		// The line that adds the most, and among those the one that has the most.
		best, gain, has := 0, -1.0, -1.0
		for i, l := range all {
			g, h := worth(l.mask&^shown), worth(l.mask)
			if g > gain || g == gain && h > has {
				best, gain, has = i, g, h
			}
		}
		picked = append(picked, all[best])
		shown |= all[best].mask
		all = slices.Delete(all, best, best+1)
	}
	slices.SortFunc(picked, func(a, b lineMark) int { return cmp.Compare(a.number, b.number) })
	var out []api.HitLine
	for _, l := range picked {
		line := trimCR(text[l.start:l.end])
		from, to, match := window(line, l, marks, q)
		h := api.HitLine{Line: l.number, Text: string(line[from:to])}
		if i := sort.Search(len(places), func(i int) bool { return places[i].At > l.start+match }); i > 0 {
			h.Place = places[i-1].Name
		}
		out = append(out, h)
	}
	return out
}

// window shows a matched phrase or the most different words of the query.
// All three offsets are relative to the start of the line.
func window(line []byte, l lineMark, marks []uint64, q *sought) (from, to, match int) {
	first := l.first - l.start
	if len(line) <= maxShown {
		return 0, len(line), first
	}
	if l.phraseEnd != 0 {
		// Keep the actual phrase, even if its words occur separately elsewhere.
		room := max(0, maxShown-(l.phraseEnd-l.first))
		from, to = clip(line, first-room/2, first)
		return from, to, first
	}
	type hit struct {
		at   int
		mask uint64
	}
	var hits []hit
	var c cutter
	// A line can be megabytes long; a stretch after the first word is enough.
	// Start at a known match so a partial word cannot count as an earlier hit.
	end := min(len(line), first+16<<10)
	// A clipped name can invent a joined suffix or a final partial word.
	if end < len(line) {
		for end > first && asciiClass[line[end]] != other {
			end--
		}
	}
	c.cut(line[first:end], func(w wordAt) {
		if w.kind == joined && w.start == 0 && first > 0 && asciiClass[line[first-1]] != other {
			return
		}
		if i := slices.Index(q.terms, w.term); i >= 0 && marks[i] != 0 && len(hits) < 256 {
			hits = append(hits, hit{first + w.start, marks[i]})
		}
	})
	best, most := max(0, first-maxShown/3), 0
	for i, h := range hits {
		start := max(0, h.at-maxShown/6)
		var mask uint64
		for _, other := range hits[i:] {
			if other.at >= start+maxShown-20 {
				break
			}
			mask |= other.mask
		}
		if n := bits.OnesCount64(mask); n > most {
			best, most, first = start, n, h.at
		}
	}
	from, to = clip(line, best, first)
	return from, to, first
}

func clip(line []byte, best, first int) (from, to int) {
	from = max(0, min(best, len(line)-maxShown))
	to = from + maxShown
	for from < to && !utf8.RuneStart(line[from]) {
		from++
	}
	for to > from && to < len(line) && !utf8.RuneStart(line[to]) {
		to--
	}
	// Do not begin in the middle of a word when a space is near.
	if i := bytes.IndexByte(line[from:min(to, from+20)], ' '); from > 0 && line[from-1] != ' ' && i >= 0 && from+i < first {
		from += i + 1
	}
	return from, to
}

type phraseRange struct{ start, end, phrase int }

// phraseReader finds where the wanted phrases are, a block of the text at a time.
type phraseReader struct {
	q      *sought
	text   []byte
	wanted []int
	cutter cutter
	at     int // where the next block begins
	recent [maxSeq]wordAt
	length int
	found  int
}

const maxRanges = 1 << 14

func (q *sought) phraseReader(text []byte) *phraseReader {
	r := &phraseReader{q: q, text: text}
	for _, cl := range q.wanted {
		if cl.phrase >= 0 {
			r.wanted = append(r.wanted, cl.phrase)
		}
	}
	return r
}

// through adds to ranges at least all that begin before end, and returns them
// in the order they begin.
func (r *phraseReader) through(end int, ranges []phraseRange) []phraseRange {
	if len(r.wanted) == 0 {
		return nil
	}
	// The next word may end a phrase that began maxSeq-1 words before it.
	for r.at < len(r.text) && r.found < maxRanges && (r.length < maxSeq || r.recent[(r.length+2)%maxSeq].start < end) {
		from := r.at
		r.at = blockEnd(r.text, from)
		r.cutter.cut(r.text[from:r.at], func(w wordAt) {
			if w.kind != part || r.found >= maxRanges {
				return
			}
			w.start, w.end = w.start+from, w.end+from
			r.length++
			r.recent[r.length%maxSeq] = w
		phrases:
			for _, p := range r.wanted {
				words := r.q.phrases[p]
				n := len(words)
				if r.length < n {
					continue
				}
				for back := range n {
					if r.recent[(r.length-back)%maxSeq].term != r.q.terms[words[n-1-back]] {
						continue phrases
					}
				}
				ranges = append(ranges, phraseRange{r.recent[(r.length-n+1)%maxSeq].start, w.end, p})
				r.found++
			}
		})
	}
	slices.SortStableFunc(ranges, func(a, b phraseRange) int { return cmp.Compare(a.start, b.start) })
	return ranges
}
