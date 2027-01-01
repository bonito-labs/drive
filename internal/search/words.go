package search

// Words are runs of letters and digits, lower-cased and without accents. Text,
// queries and paths are all cut up here, so that they cannot differ.

import (
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

const maxWord = 128 // bytes; longer words are known by their start

type wordKind uint8

const (
	// part is a word: it has a position and counts in the length of a text.
	part wordKind = iota
	// joined is all the parts of a name such as conn_timeout_ms or getUserName
	// together, given after them at the position of the first.
	joined
	// single is one character of Chinese, Japanese or Thai text, given beside
	// the pairs so that a search for one character finds it.
	single
)

type wordAt struct {
	term       uint64
	start, end int // bytes of the text
	pos        int
	kind       wordKind
}

// hashWord names a term by 48 bits of FNV-1a.
func hashWord(w []byte) uint64 {
	h := uint64(14695981039346656037)
	for _, c := range w {
		h = (h ^ uint64(c)) * 1099511628211
	}
	return (h ^ h>>48) & (1<<48 - 1)
}

const (
	other byte = iota
	lower
	upper
	digit
	joiner     // _ - . hold the parts of a name together
	apostrophe // is left out of a word
	high
)

var asciiClass = func() (t [256]byte) {
	for i := range t {
		switch c := byte(i); {
		case c >= utf8.RuneSelf:
			t[i] = high
		case c >= 'a' && c <= 'z':
			t[i] = lower
		case c >= 'A' && c <= 'Z':
			t[i] = upper
		case c >= '0' && c <= '9':
			t[i] = digit
		case c == '_' || c == '-' || c == '.':
			t[i] = joiner
		case c == '\'':
			t[i] = apostrophe
		}
	}
	return t
}()

// paired reports whether a script is written without spaces between words.
func paired(r rune) bool {
	return r >= 0x0e00 && r < 0x0e80 || // Thai
		r >= 0x3040 && r < 0x3100 || r >= 0x31f0 && r < 0x3200 || r >= 0xff66 && r < 0xffa0 || // kana
		r == 0x3005 || r >= 0x3400 && r < 0x4dc0 || r >= 0x4e00 && r < 0xa000 || r >= 0xf900 && r < 0xfb00 || r >= 0x20000 && r < 0x31000
}

// cutter cuts text into words. It keeps its buffers from one text to the next.
type cutter struct {
	word, name []byte
	pos        int
	// of the name being read
	parts, partStart, nameStart, nameEnd, namePos int
	digits                                        bool
}

// cut calls yield for every word of text, in order.
func (c *cutter) cut(text []byte, yield func(wordAt)) {
	c.pos, c.parts, c.word, c.name = 0, 0, c.word[:0], c.name[:0]
	var last byte // the class of the letter before, within a part
	for i := 0; i < len(text); {
		class := asciiClass[text[i]]
		switch class {
		case lower, digit:
			c.add(i, i+1, text[i], class == digit)
			last = class
			i++
		case upper:
			// getUser and HTTPServer part before the capital; URLs does not.
			if len(c.word) > 0 && (last == lower || last == upper && i+1 < len(text) && asciiClass[text[i+1]] == lower &&
				!(text[i+1] == 's' && (i+2 >= len(text) || asciiClass[text[i+2]] == other))) {
				c.endPart(yield)
			}
			c.add(i, i+1, text[i]+'a'-'A', false)
			last = upper
			i++
		case joiner:
			if len(c.word) > 0 && i+1 < len(text) && wordStarts(text[i+1:]) {
				c.endPart(yield)
				if c.digits && asciiClass[text[i+1]] == digit && len(c.name) < maxWord {
					// 3.14 keeps its point, so that it is not 314.
					c.name = append(c.name, text[i])
				}
			} else {
				c.endName(yield)
			}
			last = 0
			i++
		case apostrophe:
			if !(len(c.word) > 0 && i+1 < len(text) && (asciiClass[text[i+1]] == lower || asciiClass[text[i+1]] == upper)) {
				c.endName(yield)
				last = 0
			}
			i++
		case high:
			r, n := utf8.DecodeRune(text[i:])
			switch {
			case paired(r):
				c.endName(yield)
				last = 0
				i = c.pairs(text, i, yield)
				continue
			case r == '’' && len(c.word) > 0 && i+n < len(text) && asciiClass[text[i+n]] == lower:
			case unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) && len(c.word) > 0:
				up := unicode.IsUpper(r)
				if up && last == lower && len(c.word) > 0 {
					c.endPart(yield)
				}
				c.addRune(i, i+n, r)
				if last = lower; up {
					last = upper
				}
			default:
				c.endName(yield)
				last = 0
			}
			i += n
		default:
			c.endName(yield)
			last = 0
			i++
		}
	}
	c.endName(yield)
}

func wordStarts(text []byte) bool {
	switch asciiClass[text[0]] {
	case lower, upper, digit:
		return true
	case high:
		r, _ := utf8.DecodeRune(text)
		return (unicode.IsLetter(r) || unicode.IsNumber(r)) && !paired(r)
	}
	return false
}

func (c *cutter) begin(at int) {
	if len(c.word) == 0 {
		c.partStart = at
		if c.parts == 0 {
			c.nameStart, c.namePos, c.digits = at, c.pos, true
		}
	}
}

func (c *cutter) add(at, end int, b byte, isDigit bool) {
	c.begin(at)
	if len(c.word) < maxWord {
		c.word = append(c.word, b)
	}
	c.digits = c.digits && isDigit
	c.nameEnd = end
}

func (c *cutter) addRune(at, end int, r rune) {
	c.begin(at)
	if len(c.word) < maxWord {
		c.word = appendFolded(c.word, r)
		c.word = c.word[:min(len(c.word), maxWord)]
	}
	c.digits = c.digits && unicode.IsNumber(r)
	c.nameEnd = end
}

// appendFolded appends a letter in lower case and without its accent.
func appendFolded(w []byte, r rune) []byte {
	// Ligatures, the forms of Arabic letters and full-width letters.
	if r >= 0xfb00 && r < 0xfe00 || r >= 0xfe70 && r < 0xfff0 {
		for _, one := range norm.NFKC.String(string(r)) {
			if one != r {
				w = appendFolded(w, one)
				continue
			}
			w = utf8.AppendRune(w, unicode.ToLower(one))
		}
		return w
	}
	r = unicode.ToLower(r)
	switch r {
	case 'ß':
		return append(w, "ss"...)
	case 'ø':
		return append(w, 'o')
	case 'ł':
		return append(w, 'l')
	case 'đ':
		return append(w, 'd')
	case 'ς':
		r = 'σ'
	}
	if r >= 0x0300 && r < 0x0370 {
		return w // an accent of its own
	}
	var buf [utf8.UTFMax]byte
	if d := norm.NFD.Properties(buf[:utf8.EncodeRune(buf[:], r)]).Decomposition(); d != nil {
		if base, _ := utf8.DecodeRune(d); unicode.In(base, unicode.Latin, unicode.Greek, unicode.Cyrillic) {
			r = base
		}
	}
	if r == 'ſ' {
		r = 's'
	}
	return utf8.AppendRune(w, r)
}

// endPart gives the part being read and adds it to the name.
func (c *cutter) endPart(yield func(wordAt)) {
	if len(c.word) == 0 {
		return
	}
	c.name = append(c.name, c.word[:min(len(c.word), maxWord-len(c.name))]...)
	yield(wordAt{hashWord(stem(c.word)), c.partStart, c.nameEnd, c.pos, part})
	c.pos++
	c.parts++
	c.word = c.word[:0]
}

func (c *cutter) endName(yield func(wordAt)) {
	c.endPart(yield)
	if c.parts > 1 {
		yield(wordAt{hashWord(stem(c.name)), c.nameStart, c.nameEnd, c.namePos, joined})
	}
	c.parts, c.name = 0, c.name[:0]
}

// pairs gives the overlapping pairs of a run of Chinese, Japanese or Thai
// letters and returns where the run ends. A letter takes its marks with it.
func (c *cutter) pairs(text []byte, at int, yield func(wordAt)) int {
	letter := func(i int) (end int) {
		if i >= len(text) || text[i] < utf8.RuneSelf {
			return i
		}
		r, n := utf8.DecodeRune(text[i:])
		if !paired(r) || unicode.IsMark(r) && i > at || !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r) {
			return i
		}
		for end = i + n; end < len(text); end += n {
			if r, n = utf8.DecodeRune(text[end:]); !unicode.IsMark(r) {
				break
			}
		}
		return end
	}
	end := letter(at)
	if end == at {
		_, n := utf8.DecodeRune(text[at:])
		return at + n // punctuation of such a script
	}
	term := func(from, to int) uint64 {
		return hashWord(norm.NFC.Append(c.word[:0], text[from:to]...))
	}
	for first := true; ; first = false {
		next := letter(end)
		if next == end {
			kind := single
			if first {
				kind = part // alone, it is the word
				c.pos++
			}
			yield(wordAt{term(at, end), at, end, max(0, c.pos-1), kind})
			break
		}
		yield(wordAt{term(at, next), at, next, c.pos, part})
		yield(wordAt{term(at, end), at, end, c.pos, single})
		c.pos++
		at, end = end, next
	}
	c.word = c.word[:0]
	return end
}

// stem takes the common English endings off a word, in place. It is meant to be
// timid: it would rather miss a form than join two different words.
func stem(w []byte) []byte {
	n := len(w)
	if n < 4 {
		return w
	}
	for _, c := range w {
		if c < 'a' || c > 'z' {
			return w
		}
	}
	ends := func(s string) bool { return len(w) >= len(s) && string(w[len(w)-len(s):]) == s }
	switch {
	case ends("ies") && n > 4:
		return append(w[:n-3], 'y')
	case ends("sses") || ends("xes") || ends("shes") || ends("tches") || ends("rches") || ends("nches") || ends("zzes"):
		w = w[:n-2]
	case ends("s") && !ends("ss") && !ends("us") && !ends("is"):
		w = w[:n-1]
	}
	cut := 0
	if ends("ing") {
		cut = 3
	} else if ends("ed") && !ends("eed") {
		cut = 2
	}
	if rest := len(w) - cut; cut > 0 {
		switch {
		case string(w[:rest]) == "us":
			return append(w[:rest], 'e')
		case rest >= 3 && vowel(w[:rest]):
			w = w[:rest]
			if rest >= 4 && w[rest-1] == w[rest-2] && !vowel(w[rest-1:]) && w[rest-1] != 'l' && w[rest-1] != 's' && w[rest-1] != 'z' {
				w = w[:rest-1]
			}
		}
	}
	// A final e goes where the ending would have taken it: merge, merging.
	if n = len(w); n >= 4 && ends("ie") {
		return append(w[:n-2], 'y')
	}
	if n >= 4 && w[n-1] == 'e' && w[n-2] != 'e' {
		switch w[n-2] {
		case 'g', 'z', 'v', 'c', 's', 'm', 'k', 'l', 'h':
			return w[:n-1]
		}
		if n >= 6 {
			return w[:n-1]
		}
	}
	return w
}

func vowel(w []byte) bool {
	for _, c := range w {
		switch c {
		case 'a', 'e', 'i', 'o', 'u', 'y':
			return true
		}
	}
	return false
}
