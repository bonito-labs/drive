package search

import (
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// holds reports whether text has every key that q asks for.
func holds(q query, keys map[gram]bool) bool {
	for _, g := range q.all {
		if !keys[g] {
			return false
		}
	}
	for _, group := range q.any {
		if !slices.ContainsFunc(group, func(member query) bool { return holds(member, keys) }) {
			return false
		}
	}
	return true
}

var had = make([]uint64, keyLimit/64)

func keysOf(text []byte) map[gram]bool {
	keys := map[gram]bool{}
	for _, p := range appendKeys(nil, had, text, 0) {
		keys[gram(p>>32)] = true
		had[p>>38] = 0
	}
	return keys
}

// check compares what the index and the automaton say of a text with what the
// regular expression says of each of its lines. It returns how many match.
func check(t *testing.T, pattern string, ignoreCase bool, text []byte) (matched, needs int) {
	t.Helper()
	p, err := compile(api.GrepOptions{Pattern: pattern, IgnoreCase: ignoreCase})
	if err != nil || !isText(text) {
		return 0, 0
	}
	var want []int // where matching lines start
	for at := 0; at < len(text); {
		start, end := (&lineReader{text: text}).around(at)
		if p.re.Match(trimCR(text[start:end])) {
			want = append(want, start)
		}
		at = end + 1
	}
	d := newDFA(p.prog)
	var got []int
	for at := 0; at < len(text); {
		start, ok := d.find(text, at)
		if !ok {
			got = want // too large for the automaton, which is allowed
			break
		}
		if start < 0 {
			break
		}
		got = append(got, start)
		_, end := (&lineReader{text: text}).around(start)
		at = end + 1
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%q (ignore case %v) in %q: the automaton finds lines at %v, the expression at %v", pattern, ignoreCase, text, got, want)
	}
	if len(want) == 0 {
		return 0, 0
	}
	if !holds(p.need, keysOf(text)) {
		t.Fatalf("%q (ignore case %v) matches %q, which the index would rule out: %+v", pattern, ignoreCase, text, p.need)
	}
	found, _, _ := p.scan(text, 0, 0, 1<<30, newDFA(p.prog))
	if len(found) != len(want) {
		t.Fatalf("%q (ignore case %v) in %q: %d lines found, want %d", pattern, ignoreCase, text, len(found), len(want))
	}
	if !p.need.open() {
		needs = 1
	}
	return 1, needs
}

func TestPatternsAgainstRegexp(t *testing.T) {
	r := rand.New(rand.NewPCG(8, 9))
	rounds := 60_000
	if testing.Short() {
		rounds = 12_000
	}
	matched, needed := 0, 0
	for range rounds {
		text := SomeText(r, 30)
		m, n := check(t, SomePattern(r, text), r.IntN(4) == 0, []byte(text))
		matched, needed = matched+m, needed+n
	}
	if matched < rounds/4 || needed < rounds/10 {
		t.Fatalf("too little was tried: %d of %d matched, %d of those were narrowed", matched, rounds, needed)
	}
}

func FuzzPatterns(f *testing.F) {
	for _, seed := range [][2]string{
		{`\d{4}-\d{2}-\d{2}`, "on 2026-12-25\r\n"}, {`[A-Z]{4}\d{3}`, "QXJZ007"}, {`\d{9,}`, "n 1234567890\n"}, {`^\s*[{(]\s*[)}]$`, "a\n { )\r\n"},
		{`\b[0-9a-f]{32}\b`, "x 0123456789abcdef0123456789abcdef."}, {`[À-ÿ]{2}`, "aÀÖb"}, {`(?i)k{4}`, "KKkK"}, {`a$|\bz`, "a\r\nz"},
	} {
		f.Add(seed[0], false, []byte(seed[1]))
		f.Add(seed[0], true, []byte(seed[1]))
	}
	f.Fuzz(func(t *testing.T, pattern string, ignoreCase bool, text []byte) {
		check(t, pattern, ignoreCase, text)
	})
}

// A pattern with no text of three letters is still narrowed.
func TestWhatPatternsNeed(t *testing.T) {
	for pattern, text := range map[string][2]string{
		`\d{4}-\d{2}-\d{2}`:     {"2026-12-25", "20 26-1-22 5 500000"},
		`[A-Z]{4}\d{3}`:         {"QXJZ007", "Qxjz007 QXJ 007"},
		`\d{9,}`:                {"123456789", "1234 56789"},
		`\b[0-9a-f]{32}\b`:      {"0123456789abcdef0123456789abcdef", "0123456789abcde f0123456789abcdef"},
		`[À-ÿ]{2}`:              {"ÀÖ", "a À b Ö"},
		`[QX]{2}[JK][YZ]\d`:     {"QXJY1", "Qxjy1"},
		`\d{9,}|[A-Z]{8}`:       {"ABCDEFGH", "ABCD 1234"},
		`[0-9]{3}\.[0-9]{3}`:    {"123.456", "123,456 123 456"},
		`x[[:upper:]]{5}(?:y)?`: {"xABCDE", "xAbCdE"},
	} {
		p, err := compile(api.GrepOptions{Pattern: pattern})
		if err != nil {
			t.Fatal(err)
		}
		if !holds(p.need, keysOf([]byte(text[0]))) {
			t.Errorf("%q rules out %q", pattern, text[0])
		}
		if holds(p.need, keysOf([]byte(text[1]))) {
			t.Errorf("%q does not rule out %q", pattern, text[1])
		}
	}
}

// With more states than are kept, lines go to the regular expression.
func TestAutomatonThatIsTooLarge(t *testing.T) {
	pattern := `a[ab]{14}c`
	text := []byte{}
	r := rand.New(rand.NewPCG(4, 4))
	for range 40_000 {
		text = append(text, "ab"[r.IntN(2)])
	}
	text = append(text, "\nabbbbbbbbbbbbbbc\n"...)
	p, err := compile(api.GrepOptions{Pattern: pattern})
	if err != nil {
		t.Fatal(err)
	}
	d := newDFA(p.prog)
	if _, ok := d.find(text, 0); ok {
		t.Fatalf("%d states were enough", len(d.states))
	}
	if found, _, _ := p.scan(text, 0, 0, 10, newDFA(p.prog)); len(found) != 1 || found[0].Line != 2 {
		t.Fatalf("found %+v", found)
	}
}
