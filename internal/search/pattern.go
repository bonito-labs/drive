package search

import (
	"bytes"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
)

const (
	maxPattern  = 4096
	maxVariants = 16
	maxClass    = 8
)

// pattern is a compiled search. Need narrows it by the keys of the index, and
// find or else prog rules out most lines before the regular expression runs.
type pattern struct {
	re    *regexp.Regexp
	find  literals // every matching line holds one of these; empty when unknown
	plain bool     // a line that holds one of find matches
	need  query
	prog  *syntax.Prog
}

func compile(opt api.GrepOptions) (*pattern, error) {
	text := opt.Pattern
	switch {
	case text == "":
		return nil, api.Errorf(api.CodeInvalid, "Say what to search for.")
	case len(text) > maxPattern:
		return nil, api.Errorf(api.CodeInvalid, "That search pattern is longer than %d bytes.", maxPattern)
	}
	if opt.Literal {
		text = regexp.QuoteMeta(text)
	}
	if opt.IgnoreCase {
		text = "(?i)" + text
	}
	re, err := regexp.Compile(text)
	if err != nil {
		return nil, api.Errorf(api.CodeInvalid, "That search pattern is not valid: %v", err)
	}
	tree, err := syntax.Parse(text, syntax.Perl)
	if err != nil {
		return nil, api.Errorf(api.CodeInvalid, "That search pattern is not valid: %v", err)
	}
	tree = tree.Simplify()
	p := &pattern{re: re}
	if p.prog, err = syntax.Compile(tree); err != nil {
		return nil, api.Errorf(api.CodeInvalid, "That search pattern is not valid: %v", err)
	}
	a := analyze(tree, false)
	if a.exact != nil {
		p.find, p.plain = *a.exact, a.whole && !a.exact.loose
	} else {
		p.find = a.best
	}
	if p.find.width() == 0 {
		p.find, p.plain = literals{}, false
	}
	if slices.ContainsFunc(p.find.list, func(s string) bool { return strings.ContainsAny(s, "\r\n") }) {
		p.plain = false // a line does not hold its own ending
	}
	runs, need := runsOf(tree)
	p.need = and(and(a.query(false), analyze(tree, true).query(true)), and(runs.query(), need))
	return p, nil
}

// literals is a small set of strings. With fold, they are lower case and ASCII
// letters match either case.
type literals struct {
	list  []string
	fold  bool
	loose bool // letters that had to be in one case are now matched in either
}

func (l literals) width() int {
	if len(l.list) == 0 {
		return 0
	}
	shortest := len(l.list[0])
	for _, s := range l.list {
		shortest = min(shortest, len(s))
	}
	return shortest
}

func (l literals) lowered() literals {
	if l.fold {
		return l
	}
	lower, loose := make([]string, len(l.list)), l.loose
	for i, s := range l.list {
		lower[i] = string(lowerASCII(nil, []byte(s)))
		loose = loose || strings.ContainsFunc(s, func(r rune) bool { return r < utf8.RuneSelf && unicode.IsLetter(r) })
	}
	slices.Sort(lower)
	return literals{slices.Compact(lower), true, loose}
}

func join(a, b literals, combine func(a, b []string) []string) (literals, bool) {
	if a.fold != b.fold {
		a, b = a.lowered(), b.lowered()
	}
	all := combine(a.list, b.list)
	slices.Sort(all)
	all = slices.Compact(all)
	return literals{all, a.fold, a.loose || b.loose}, len(all) <= maxVariants
}

func cross(a, b []string) []string {
	var all []string
	for _, x := range a {
		for _, y := range b {
			all = append(all, x+y)
		}
	}
	return all
}

func union(a, b []string) []string { return slices.Concat(a, b) }

// analysis is what must be true of any text a part of the pattern matches.
type analysis struct {
	exact *literals // all it can match, when that is a small set
	whole bool      // exact is the entire condition, with no anchors dropped
	best  literals  // otherwise, it holds one of these
	need  query     // and these keys
}

func (a analysis) query(shaped bool) query {
	if a.exact != nil {
		return a.exact.query(shaped)
	}
	return a.need
}

func only(list []string, fold, whole bool) analysis {
	return analysis{exact: &literals{list: list, fold: fold}, whole: whole}
}

// analyze reads re as a pattern over text, or when shaped over shape symbols.
func analyze(re *syntax.Regexp, shaped bool) analysis {
	switch re.Op {
	case syntax.OpEmptyMatch:
		return only([]string{""}, false, true)
	case syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText, syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return only([]string{""}, false, false)
	case syntax.OpLiteral:
		if shaped {
			subs := make([]analysis, len(re.Rune))
			for i, r := range re.Rune {
				subs[i] = shapesOf(orbit(r, re.Flags))
			}
			return concat(subs, shaped)
		}
		if re.Flags&syntax.FoldCase == 0 {
			return only([]string{string(re.Rune)}, false, true)
		}
		if slices.ContainsFunc(re.Rune, func(r rune) bool { return r >= utf8.RuneSelf }) {
			return concat(splitFolded(re), shaped)
		}
		return only([]string{strings.ToLower(string(re.Rune))}, true, true)
	case syntax.OpCharClass:
		if shaped {
			return shapesOf(re.Rune)
		}
		var list []string
		for i := 0; i < len(re.Rune); i += 2 {
			if int(re.Rune[i+1]-re.Rune[i])+len(list) >= maxClass {
				return analysis{}
			}
			for r := re.Rune[i]; r <= re.Rune[i+1]; r++ {
				list = append(list, string(r))
			}
		}
		if len(list) == 0 {
			return analysis{}
		}
		return only(list, false, true)
	case syntax.OpCapture:
		return analyze(re.Sub[0], shaped)
	case syntax.OpPlus:
		a := analyze(re.Sub[0], shaped)
		if a.exact != nil {
			return analysis{best: *a.exact, need: a.exact.query(shaped)}
		}
		return a
	case syntax.OpQuest:
		a := analyze(re.Sub[0], shaped)
		if a.exact == nil {
			return analysis{}
		}
		all, ok := join(*a.exact, literals{list: []string{""}, fold: a.exact.fold}, union)
		if !ok {
			return analysis{}
		}
		return analysis{exact: &all, whole: a.whole}
	case syntax.OpConcat:
		subs := make([]analysis, len(re.Sub))
		for i, sub := range re.Sub {
			subs[i] = analyze(sub, shaped)
		}
		return concat(subs, shaped)
	case syntax.OpAlternate:
		return alternate(re.Sub, shaped)
	}
	return analysis{}
}

// shapesOf is the analysis in shape symbols of one character out of the ranges.
func shapesOf(ranges []rune) analysis {
	var list []string
	add := func(s string) {
		if len(list) <= maxVariants && !slices.Contains(list, s) {
			list = append(list, s)
		}
	}
	for i := 0; i < len(ranges); i += 2 {
		lo, hi := ranges[i], ranges[i+1]
		for r := lo; r <= hi && r < utf8.RuneSelf; r++ {
			add(string(shapeByte[r : r+1]))
		}
		if hi >= utf8.RuneSelf {
			for n := width(max(lo, utf8.RuneSelf)); n <= width(hi); n++ {
				add(strings.Repeat("\x80", n))
			}
		}
	}
	if len(list) == 0 || len(list) > maxVariants {
		return analysis{}
	}
	return only(list, false, true)
}

// splitFolded leaves out the letters whose other case is not ASCII.
func splitFolded(re *syntax.Regexp) []analysis {
	var parts []analysis
	var run []rune
	flush := func() {
		if len(run) > 0 {
			parts = append(parts, only([]string{strings.ToLower(string(run))}, true, true))
			run = nil
		}
	}
	for _, r := range re.Rune {
		if r < utf8.RuneSelf {
			run = append(run, r)
			continue
		}
		flush()
		parts = append(parts, analysis{})
	}
	flush()
	return parts
}

func concat(subs []analysis, shaped bool) analysis {
	all := analysis{whole: true}
	run, known := literals{list: []string{""}}, true
	flush := func() {
		all.need = and(all.need, run.query(shaped))
		if run.width() > all.best.width() {
			all.best = run
		}
		run = literals{list: []string{""}}
	}
	for _, sub := range subs {
		all.whole = all.whole && sub.whole
		if sub.exact == nil {
			known = false
			flush()
			all.need = and(all.need, sub.need)
			if sub.best.width() > all.best.width() {
				all.best = sub.best
			}
			continue
		}
		longer, ok := join(run, *sub.exact, cross)
		if !ok {
			known = false
			flush()
			longer = *sub.exact
		}
		run = longer
	}
	if known {
		return analysis{exact: &run, whole: all.whole}
	}
	flush()
	return all
}

func alternate(subs []*syntax.Regexp, shaped bool) analysis {
	first := analyze(subs[0], shaped)
	known, whole := first.exact != nil, first.whole
	exact, best, need := first.exact, first.best, first.query(shaped)
	if known {
		best = *exact
	}
	for _, sub := range subs[1:] {
		a := analyze(sub, shaped)
		need = or(need, a.query(shaped))
		its := a.best
		if a.exact != nil {
			its = *a.exact
		}
		ok := false
		if best.width() > 0 && its.width() > 0 {
			best, ok = join(best, its, union)
		}
		if !ok {
			best = literals{}
		}
		if known = known && a.exact != nil; known {
			var all literals
			if all, known = join(*exact, *a.exact, union); known {
				exact, whole = &all, whole && a.whole
			}
		}
	}
	if known {
		return analysis{exact: exact, whole: whole}
	}
	return analysis{best: best, need: need}
}

// finder walks the places in a text where one of a few strings starts.
type finder struct {
	list []string
	next []int
}

func newFinder(list []string) *finder {
	f := &finder{list: list, next: make([]int, len(list))}
	for i := range f.next {
		f.next[i] = -1
	}
	return f
}

// from returns the first place at or after start, or -1.
func (f *finder) from(text []byte, start int) int {
	first := -1
	for i, s := range f.list {
		if f.next[i] < start {
			at := bytes.Index(text[start:], []byte(s))
			if at < 0 {
				f.next[i] = len(text) + 1
			} else {
				f.next[i] = start + at
			}
		}
		if at := f.next[i]; at <= len(text) && (first < 0 || at < first) {
			first = at
		}
	}
	return first
}

// Go's (?i)k also matches the Kelvin sign and (?i)s the long s.
var (
	kelvin = []byte("K")
	longS  = []byte("ſ")
)

func lowerASCII(dst, src []byte) []byte {
	dst = append(dst[:0], src...)
	for i, c := range dst {
		if c-'A' < 26 {
			dst[i] = c + 'a' - 'A'
		}
	}
	return dst
}
