package search

import (
	"context"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

type Limits struct {
	Docs, Text, Segments, Idle, WarmFiles int
	WarmBytes                             int64
	Rows                                  int // files in a chunk of a listing
}

// OpenWith opens an index whose limits are small enough to reach in a test.
func OpenWith(dir string, l Limits) (*Index, error) {
	return open(dir, func(x *Index) {
		x.limits = limits{docs: l.Docs, text: l.Text, pairs: 1 << 20, segments: l.Segments, idle: l.Idle, warmFiles: l.WarmFiles, warmBytes: l.WarmBytes, noSync: true, rows: max(l.Rows, 1)}
	})
}

// Wait returns when the folder is loaded and no warm run and no merge is going on.
func (x *Index) Wait() {
	<-x.loaded
	for {
		x.mu.Lock()
		busy := x.merging || x.warming
		x.mu.Unlock()
		if !busy {
			return
		}
		time.Sleep(100 * time.Microsecond)
	}
}

// Elapse makes the index think that d has passed. Nothing else may be using it.
func (x *Index) Elapse(d time.Duration) { x.start = x.start.Add(-d) }

// May reports which files a search for this would read.
func (x *Index) May(pattern string, ignoreCase bool) (func(File) bool, error) {
	p, err := compile(api.GrepOptions{Pattern: pattern, IgnoreCase: ignoreCase})
	if err != nil {
		return nil, err
	}
	filter, err := x.filter(p.need)
	return func(f File) bool { return filter.verdict(f) != cannotMatch }, err
}

// Lines are made of these, so that digits, cases, hex, punctuation, more than
// one byte to a character and both line ends come up often.
var fragments = []string{
	"2026", "-", "12", "0", "7", "123456789", "deadbeef", "0123abcdef", "A", "BC", "QXJZ", "a", "f", "g", "xy", "Ab", "k", "K", "K", "s", "S", "ſ",
	"é", "É", "ÀÖ", "日本", "😀", " ", "  ", "\t", "_", ".", ",", "{", "}", "(", ")", "[", "~", "@", "\n", "\r\n", "\r", "\v",
}

func SomeText(r *rand.Rand, n int) string {
	var b strings.Builder
	for range r.IntN(n + 1) {
		piece := fragments[r.IntN(len(fragments))]
		times := 1
		if r.IntN(12) == 0 {
			times = 1 + r.IntN(40)
		}
		b.WriteString(strings.Repeat(piece, times))
	}
	return b.String()
}

var atoms = []string{
	`\d`, `\D`, `\w`, `\W`, `\s`, `\S`, `[0-9a-f]`, `[A-Z]`, `[a-z]`, `[A-Za-z]`, `[0-9]`, `[À-ÿ]`, `[^a]`, `[QX]`, `[~^]`, `[{(]`, `[)}]`, `[é日]`, `[a-zé]`, `[[:upper:]]`, `\pL`, `\p{Lu}`, `\PL`,
	".", "^", "$", `\b`, `\B`, `\A`, `\z`, "(?m:^)", "(?m:$)", "(?s:.)", `\r`, `\n`, "-", "_", `\.`, " ", "(?i:k)", "(?i:s)", "(?i:é)", "(?i:abc)", "(?i:[a-z])", "2026", "QXJZ", "é", "日本", "😀",
}

// escape writes one character of a text as a pattern for it or for its like.
func escape(r *rand.Rand, c rune) string {
	like := []string{`.`}
	switch {
	case c >= '0' && c <= '9':
		like = []string{`\d`, `[0-9]`, `[0-9a-f]`, `\w`}
	case c >= 'a' && c <= 'f':
		like = []string{`[a-f]`, `[0-9a-f]`, `[a-z]`, `\w`, `(?i:[a-z])`}
	case c >= 'a' && c <= 'z':
		like = []string{`[a-z]`, `\w`, `[A-Za-z]`}
	case c >= 'A' && c <= 'Z':
		like = []string{`[A-Z]`, `\w`, `[0-9A-F]`, `(?i:[a-z])`}
	case c >= 0x80:
		like = []string{`[^a]`, `[\x{80}-\x{10ffff}]`, `[À-ÿ]`, `\pL`, `.`}
	case c == ' ' || c == '\t':
		like = []string{`\s`, ` `}
	}
	switch r.IntN(3) {
	case 0:
		return like[r.IntN(len(like))]
	case 1:
		if c < 0x80 || r.IntN(2) == 0 {
			return "(?i:" + quote(c) + ")"
		}
	}
	return quote(c)
}

func quote(c rune) string {
	if strings.ContainsRune(`\.+*?()|[]{}^$`, c) {
		return `\` + string(c)
	}
	return string(c)
}

// like makes a pattern from a piece of a text, so that it often matches.
func like(r *rand.Rand, text string) string {
	chars := []rune(text)
	if len(chars) == 0 {
		return "a"
	}
	from := r.IntN(len(chars))
	to := min(len(chars), from+1+r.IntN(14))
	if r.IntN(6) == 0 {
		to = min(len(chars), from+1+r.IntN(70))
	}
	var parts []string
	for i := from; i < to; i++ {
		part, n := escape(r, chars[i]), 1
		for i+n < to && chars[i+n] == chars[i] {
			n++
		}
		if n > 1 && r.IntN(2) == 0 {
			i += n - 1
			part += []string{"{" + itoa(n) + "}", "{" + itoa(n) + ",}", "{1," + itoa(n) + "}", "+", "*"}[r.IntN(5)]
		} else if r.IntN(10) == 0 {
			part = "(?:" + part + "|" + atoms[r.IntN(len(atoms))] + ")"
		} else if r.IntN(12) == 0 {
			part += []string{"?", "*", "+", "{0,2}", "{2}"}[r.IntN(5)]
		}
		parts = append(parts, part)
	}
	p := strings.Join(parts, "")
	switch r.IntN(10) {
	case 0:
		p = "^" + p
	case 1:
		p += "$"
	case 2:
		p = `\b` + p
	case 3:
		p = "(?:" + p + "|" + like(r, text) + ")"
	case 4:
		p = "(?:" + p + ")" + []string{"?", "+", "{2}"}[r.IntN(3)] + like(r, text)
	}
	return p
}

func itoa(n int) string { return strings.TrimSpace(string([]rune{rune('0' + n/10), rune('0' + n%10)})) }

func SomePattern(r *rand.Rand, text string) string {
	if r.IntN(4) > 0 {
		return like(r, text)
	}
	var b strings.Builder
	for range 1 + r.IntN(6) {
		b.WriteString(atoms[r.IntN(len(atoms))])
		if r.IntN(5) == 0 {
			b.WriteString([]string{"*", "+", "?", "{3}", "{4,}", "{2,5}", "{9}", "{32}", "|"}[r.IntN(9)])
		}
	}
	return b.String()
}

// LoadUntil checks one segment, unless ctx ends first.
func LoadUntil(ctx context.Context, path string) error {
	s, _, err := loadSegmentUntil(ctx, path)
	if err == nil {
		s.file.Close()
	}
	return err
}
