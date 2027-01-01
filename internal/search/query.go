package search

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
)

const (
	maxQuery = 2048 // bytes
	maxTerms = 32
	maxSeq   = 16 // words of a phrase

	maxPhrases = 8
)

// filler are the words of a question that say little. Beside other words they
// still make a file an answer, but put no file ahead of another.
var filler = func() map[uint64]bool {
	m := map[uint64]bool{}
	for _, w := range strings.Fields("a an and are as at be by can do does for from how i in is it its my of on or our should that the there this to up was we what when where which who why will with you") {
		m[hashWord(stem([]byte(w)))] = true
	}
	return m
}()

// clause is one thing a query asks for.
type clause struct {
	// Indexes in words.terms of the words, which follow one another when phrase.
	words []int
	whole int // index of the joined name, or -1
	// phrase is the index of the phrase in words.phrases, or -1.
	phrase int
	// must is set for what stood in quotes: a file without it is no answer.
	must bool
	// spare is set for a filler word beside other words.
	spare bool
}

// sought is a parsed query.
type sought struct {
	terms   []uint64 // of single words and joined names
	longest int      // longest accepted phrase, including excluded names
	phrases [][]int  // indexes in terms
	wanted  []clause
	left    []clause // a file with one of these is left out
	// scored marks terms used by at least one non-spare wanted clause.
	scored []bool
	// asked are the phrases that are wanted, not only excluded.
	asked []bool
	// scoring are the indexes of the scored terms. A phrase only decides whether
	// a file is an answer: how often it is there is not in the index, and the
	// best answers could not be found without reading every file with its words.
	scoring []int
}

func (s *sought) term(t uint64) int {
	if i := slices.Index(s.terms, t); i >= 0 {
		return i
	}
	if len(s.terms) >= maxTerms {
		return -1
	}
	s.terms = append(s.terms, t)
	s.scored = append(s.scored, false)
	return len(s.terms) - 1
}

// phrase returns the index of a phrase of words, adding it if it is new.
func (s *sought) phrase(words []int) int {
	for i, have := range s.phrases {
		if slices.Equal(have, words) {
			return i
		}
	}
	if len(s.phrases) >= maxPhrases {
		return -1
	}
	s.longest = max(s.longest, len(words))
	s.phrases = append(s.phrases, words)
	s.asked = append(s.asked, false)
	return len(s.phrases) - 1
}

// name is one word of a query, or several that a joiner holds together.
type name struct {
	words []uint64
	whole uint64
}

func split(c *cutter, text string) []name {
	var out []name
	var parts []uint64
	starts := map[int]int{} // position of a part to its place in parts
	c.cut([]byte(text), func(w wordAt) {
		switch w.kind {
		case part:
			starts[w.pos] = len(parts)
			parts = append(parts, w.term)
			out = append(out, name{words: parts[len(parts)-1 : len(parts) : len(parts)]})
		case joined:
			// Its parts were given as words of their own; they become one.
			from := starts[w.pos]
			joined := name{words: slices.Clone(parts[from:]), whole: w.term}
			out = append(out[:len(out)-(len(parts)-from)], joined)
		}
	})
	return out
}

// parse reads a query. Nothing in it is an error but having no word to look for.
func parse(query string) (*sought, error) {
	if len(query) > maxQuery {
		query = strings.ToValidUTF8(query[:maxQuery], "")
	}
	s := &sought{}
	var c cutter
	for rest := query; ; {
		rest = strings.TrimLeftFunc(rest, unicode.IsSpace)
		if rest == "" {
			break
		}
		without := false
		if after, ok := strings.CutPrefix(rest, "-"); ok && after != "" {
			if r, _ := utf8.DecodeRuneInString(after); r == '"' || unicode.IsLetter(r) || unicode.IsNumber(r) {
				rest, without = after, true
			}
		}
		var chunk string
		quoted := false
		if after, ok := strings.CutPrefix(rest, `"`); ok {
			if inside, then, closed := strings.Cut(after, `"`); closed {
				chunk, rest, quoted = inside, then, true
			} else {
				rest = after // a quote on its own
				continue
			}
		} else {
			end := strings.IndexFunc(rest, func(r rune) bool { return unicode.IsSpace(r) || r == '"' })
			if end < 0 {
				end = len(rest)
			}
			chunk, rest = rest[:end], rest[end:]
		}
		found := split(&c, chunk)
		if quoted {
			var all []uint64
			for _, n := range found {
				all = append(all, n.words...)
			}
			if len(all) > 1 {
				found = []name{{words: all[:min(len(all), maxSeq)]}}
			}
		}
		for _, n := range found {
			s.add(n, quoted, without)
		}
	}
	if len(s.wanted) == 0 {
		if len(s.left) > 0 {
			return nil, api.Errorf(api.CodeInvalid, "Add a word to search for, besides the ones to leave out.")
		}
		return nil, api.Errorf(api.CodeInvalid, "Type a word to search for.")
	}
	said := func(cl clause) bool { return cl.must || len(cl.words) > 1 || !filler[s.terms[cl.words[0]]] }
	hasContent := slices.ContainsFunc(s.wanted, said)
	for i, cl := range s.wanted {
		if hasContent && !said(cl) {
			s.wanted[i].spare = true
			continue
		}
		for _, k := range cl.words {
			s.scored[k] = true
		}
		if cl.whole >= 0 {
			s.scored[cl.whole] = true
		}
	}
	for i, yes := range s.scored {
		if yes {
			s.scoring = append(s.scoring, i)
		}
	}
	return s, nil
}

// add makes a clause of a name. Quoted words and an excluded name must follow
// one another; the parts of a wanted name may be anywhere.
func (s *sought) add(n name, quoted, without bool) {
	// Only accepted clauses should use up the term budget.
	start := len(s.terms)
	discard := func() {
		s.terms = s.terms[:start]
		s.scored = s.scored[:start]
	}
	cl := clause{whole: -1, phrase: -1, must: quoted}
	for _, t := range n.words {
		i := s.term(t)
		if i < 0 {
			discard()
			return
		}
		cl.words = append(cl.words, i)
	}
	if n.whole != 0 {
		if cl.whole = s.term(n.whole); cl.whole < 0 {
			discard()
			return
		}
	}
	if len(cl.words) > 1 && (quoted || without) {
		if cl.phrase = s.phrase(cl.words); cl.phrase < 0 {
			discard()
			return
		}
	}
	if without {
		s.left = append(s.left, cl)
		return
	}
	s.wanted = append(s.wanted, cl)
	if cl.phrase >= 0 {
		s.asked[cl.phrase] = true
	}
}

// has reports whether a file with these counts of terms and phrases has what a
// clause asks for.
func (s *sought) has(cl clause, terms, phrases []uint32) bool {
	switch {
	case cl.whole >= 0 && terms[cl.whole] > 0:
		return true
	case cl.phrase >= 0:
		return phrases[cl.phrase] > 0
	}
	return !slices.ContainsFunc(cl.words, func(i int) bool { return terms[i] == 0 })
}

// answers reports whether a file with these counts is an answer, and whether it
// has all that is asked for.
func (s *sought) answers(terms, phrases []uint32) (yes, all bool) {
	all = true
	for _, cl := range s.wanted {
		if s.has(cl, terms, phrases) {
			yes = true
			continue
		}
		if cl.must {
			return false, false
		}
		all = all && cl.spare
		// Some of the words of a name are enough to be an answer.
		yes = yes || slices.ContainsFunc(cl.words, func(i int) bool { return terms[i] > 0 })
	}
	if slices.ContainsFunc(s.left, func(cl clause) bool { return s.has(cl, terms, phrases) }) {
		return false, false
	}
	return yes, all
}
