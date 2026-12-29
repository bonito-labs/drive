package search

import (
	"math/bits"
	"regexp/syntax"
	"unicode"
	"unicode/utf8"
)

// Beside its trigrams a segment keeps two more kinds of key in one dictionary.
// A shape is a short piece of a line with each digit, letter case and non-ASCII
// byte written as one symbol. A run says that the content has that many bytes of
// one class in a row.
const (
	shapeKeys gram = 1 << 24
	runKeys   gram = 2 << 24
	keyLimit  gram = 3 << 24

	// Four finds a short code or number, six tells a date from other digits.
	shortShape, longShape = 4, 6
)

var shapeByte = func() (t [256]byte) {
	for i := range t {
		switch c := byte(i); {
		case c >= utf8.RuneSelf:
			t[i] = utf8.RuneSelf
		case c-'0' < 10:
			t[i] = '0'
		case c-'A' < 26:
			t[i] = 'A'
		case c-'a' < 26:
			t[i] = 'a'
		default:
			t[i] = c
		}
	}
	return t
}()

// plainShape marks the symbols of ordinary prose. A shape of only these says too
// little to be worth its place.
var plainShape = [256]bool{'a': true, ' ': true, '\t': true, '\r': true}

// eachShape yields the key of every shape in data. It reads raw text and shape
// symbols alike, as shapeByte maps a symbol to itself.
func eachShape(data []byte, yield func(gram)) {
	var window uint64
	length, mark := 0, -longShape
	for _, c := range data {
		if c == '\n' {
			length, mark = 0, -longShape
			continue
		}
		s := shapeByte[c]
		window = window<<8 | uint64(s)
		length++
		if !plainShape[s] {
			mark = length
		}
		for _, n := range [...]int{shortShape, longShape} {
			if length >= n && length-mark < n {
				yield(shapeKey(window&(1<<(8*n)-1) | uint64(n)<<56))
			}
		}
	}
}

// Two shapes may share a key, which only means that more files are read.
func shapeKey(v uint64) gram { return shapeKeys | gram(v*0x9e3779b97f4a7c15>>40) }

const (
	digitRun = iota
	hexRun
	upperRun
	wordRun
	highRun // non-ASCII, in bytes
	runClasses
)

// The steps are close where common lengths are: years, ids, hashes of 32, 40 and 64.
var runSteps = [...]int{4, 8, 12, 16, 20, 24, 32, 40, 64}

var classes = func() (t [256]uint8) {
	for i := range t {
		c := byte(i)
		digit, upper, lower := c-'0' < 10, c-'A' < 26, c-'a' < 26
		for class, in := range [runClasses]bool{
			digitRun: digit,
			hexRun:   digit || c-'a' < 6 || c-'A' < 6,
			upperRun: upper,
			wordRun:  digit || upper || lower || c == '_',
			highRun:  c >= utf8.RuneSelf,
		} {
			if in {
				t[i] |= 1 << class
			}
		}
	}
	return t
}()

func runKey(class, step int) gram { return runKeys | gram(class*len(runSteps)+step) }

// eachRun yields the keys of the runs that data holds.
func eachRun(data []byte, yield func(gram)) {
	var start, longest [runClasses]int
	var in uint8
	note := func(at int, changed uint8) {
		for ; changed != 0; changed &= changed - 1 {
			class := bits.TrailingZeros8(changed)
			if in&(1<<class) != 0 {
				longest[class] = max(longest[class], at-start[class])
			} else {
				start[class] = at
			}
		}
	}
	for i, c := range data {
		if now := classes[c]; now != in {
			note(i, now^in)
			in = now
		}
	}
	note(len(data), in)
	for class, n := range longest {
		for step, least := range runSteps {
			if n >= least {
				yield(runKey(class, step))
			}
		}
	}
}

// span is what every match of a part of a pattern holds of one class, in bytes.
type span struct {
	all      bool // a match is nothing but the class, and pre, suf and best are its least length
	pre, suf int  // at its start and end
	best     int  // somewhere in it
}

type spans [runClasses]span

func whole(n int) span { return span{all: true, pre: n, suf: n, best: n} }

var empty = func() (s spans) {
	for i := range s {
		s[i] = whole(0)
	}
	return s
}()

func then(a, b spans) (out spans) {
	// No step is longer, so there is no use in counting further.
	most := runSteps[len(runSteps)-1]
	for i, x := range a {
		y := b[i]
		s := span{all: x.all && y.all, pre: x.pre, suf: y.suf, best: max(x.best, y.best, x.suf+y.pre)}
		if x.all {
			s.pre += y.pre
		}
		if y.all {
			s.suf += x.suf
		}
		s.pre, s.suf, s.best = min(s.pre, most), min(s.suf, most), min(s.best, most)
		out[i] = s
	}
	return out
}

// runes is one character out of the ranges, given as pairs.
func runes(ranges []rune) (out spans) {
	if len(ranges) == 0 {
		return out
	}
	least := utf8.UTFMax
	var in uint8 = 1<<runClasses - 1
	for i := 0; i < len(ranges) && in != 0; i += 2 {
		lo, hi := ranges[i], ranges[i+1]
		least = min(least, width(lo))
		for r := lo; r <= hi && r < utf8.RuneSelf; r++ {
			in &= classes[r]
		}
		if hi >= utf8.RuneSelf {
			in &= 1 << highRun
		}
	}
	for i := range out {
		if in&(1<<i) != 0 {
			out[i] = whole(least)
		}
	}
	return out
}

func width(r rune) int {
	if n := utf8.RuneLen(r); n > 0 {
		return n
	}
	return 3 // a surrogate, which no text holds
}

// orbit is every character that r of a literal stands for, as pairs.
func orbit(r rune, flags syntax.Flags) []rune {
	list := []rune{r, r}
	if flags&syntax.FoldCase != 0 {
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			list = append(list, f, f)
		}
	}
	return list
}

// runsOf returns what every match of re holds of each class, and what it needs
// because of the alternatives inside it.
func runsOf(re *syntax.Regexp) (spans, query) {
	switch re.Op {
	case syntax.OpEmptyMatch, syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText, syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return empty, query{}
	case syntax.OpLiteral:
		all := empty
		for _, r := range re.Rune {
			all = then(all, runes(orbit(r, re.Flags)))
		}
		return all, query{}
	case syntax.OpCharClass:
		return runes(re.Rune), query{}
	case syntax.OpCapture, syntax.OpPlus:
		return runsOf(re.Sub[0])
	case syntax.OpStar, syntax.OpQuest:
		inner, _ := runsOf(re.Sub[0])
		for i, s := range inner {
			inner[i] = span{all: s.all}
		}
		return inner, query{}
	case syntax.OpConcat:
		all, need := empty, query{}
		for _, sub := range re.Sub {
			s, q := runsOf(sub)
			all, need = then(all, s), and(need, q)
		}
		return all, need
	case syntax.OpAlternate:
		var all spans
		var need query
		for n, sub := range re.Sub {
			s, q := runsOf(sub)
			q = and(q, s.query())
			if n == 0 {
				all, need = s, q
				continue
			}
			need = or(need, q)
			for i, x := range all {
				y := s[i]
				all[i] = span{all: x.all && y.all, pre: min(x.pre, y.pre), suf: min(x.suf, y.suf), best: min(x.best, y.best)}
			}
		}
		return all, need
	}
	return spans{}, query{}
}

func (s spans) query() query {
	var q query
	for class, x := range s {
		for step := len(runSteps) - 1; step >= 0; step-- {
			if x.best >= runSteps[step] {
				q.all = append(q.all, runKey(class, step))
				break
			}
		}
	}
	return q
}
