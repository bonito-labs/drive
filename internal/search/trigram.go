package search

import (
	"bytes"
	"slices"
)

// gram is a key of the dictionary: three bytes of folded text, a shape or a run.
type gram uint32

// query is a condition on the keys of a text. The zero query is always true.
type query struct {
	all []gram
	any [][]query // each group needs one of its members
}

func (q query) open() bool { return len(q.all) == 0 && len(q.any) == 0 }

func and(a, b query) query {
	all := slices.Concat(a.all, b.all)
	slices.Sort(all)
	return query{slices.Compact(all), slices.Concat(a.any, b.any)}
}

func or(a, b query) query {
	if a.open() || b.open() {
		return query{}
	}
	return query{any: [][]query{{a, b}}}
}

// query is what a text must have to hold one of the strings, which are of text
// or, when shaped, of shape symbols.
func (l literals) query(shaped bool) query {
	var group []query
	for _, s := range l.list {
		var q query
		if shaped {
			eachShape([]byte(s), func(g gram) { q.all = append(q.all, g) })
			slices.Sort(q.all)
			q.all = slices.Compact(q.all)
		} else {
			q.all = trigrams(fold([]byte(s)))
		}
		if q.open() {
			return query{}
		}
		group = append(group, q)
	}
	switch len(group) {
	case 0:
		return query{}
	case 1:
		return group[0]
	}
	return query{any: [][]query{group}}
}

// fold is applied to indexed text and to queries alike. It must send every
// spelling that Go's (?i) treats as an ASCII letter to that lower case letter.
func fold(text []byte) []byte {
	text = lowerASCII(nil, text)
	if bytes.Contains(text, kelvin) {
		text = bytes.ReplaceAll(text, kelvin, []byte("k"))
	}
	if bytes.Contains(text, longS) {
		text = bytes.ReplaceAll(text, longS, []byte("s"))
	}
	return text
}

// trigrams returns the sorted distinct trigrams of folded text, leaving out
// those that cross a line.
func trigrams(text []byte) []gram {
	var list []gram
	for i := 2; i < len(text); i++ {
		if text[i] != '\n' && text[i-1] != '\n' && text[i-2] != '\n' {
			list = append(list, gram(text[i-2])<<16|gram(text[i-1])<<8|gram(text[i]))
		}
	}
	slices.Sort(list)
	return slices.Compact(list)
}
