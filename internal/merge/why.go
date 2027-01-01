package merge

import (
	"slices"
	"strconv"
	"strings"
	"unicode"
)

const mayDepend = "The two edits touch each other, so they may depend on each other."

func (j *job) noun() string {
	if j.kind.family == table {
		return "row"
	}
	return "line"
}

// clean makes a name from the file safe to show.
func clean(name string, most int) string {
	var out []rune
	for _, r := range name {
		if len(out) == most {
			break
		}
		if !unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			out = append(out, r)
		}
	}
	return string(out)
}

// span names units by number: "line 3" or "lines 3 to 5".
func span(noun string, first, last int) string {
	if last > first {
		return noun + "s " + strconv.Itoa(first) + " to " + strconv.Itoa(last)
	}
	return noun + " " + strconv.Itoa(first)
}

func after(noun string, n int) string {
	if n == 0 {
		return "at the start"
	}
	return "after " + span(noun, n, n)
}

// Touching reports whether what keeps two edits apart is that one is next to
// the other, not that both changed the same lines.
func Touching(name string, base, ours, theirs []byte) bool {
	return Why(name, base, ours, theirs) == mayDepend
}

// clash says what is in the way in a region that both sides changed, in lines of ours.
func (j *job) clash(r region, took [3][]hunk) string {
	if j.kind.family == table {
		if why := j.sameCell(r); why != "" {
			return why
		}
	}
	if j.kind.family == data {
		if why := j.samePlace(); why != "" {
			return why
		}
	}
	noun := j.noun()
	o, t := took[inOurs], took[inTheirs]
	mine, other := r.to[inOurs]-r.from[inOurs], r.to[inTheirs]-r.from[inTheirs]
	switch {
	case r.from[inBase] == r.to[inBase]:
		return "Both added something " + after(noun, r.from[inOurs]) + "."
	case !overlap(o, t):
		return mayDepend
	case mine == 0 && other == 0:
		return "Both removed some of the same " + noun + "s " + after(noun, r.from[inOurs]) + "."
	case mine == 0:
		return "One side deleted the " + noun + " " + after(noun, r.from[inOurs]) + ", the other changed it."
	}
	at := span(noun, r.from[inOurs]+1, r.to[inOurs])
	if other == 0 {
		return "One side deleted " + at + ", the other changed it."
	}
	return "Both changed " + at + "."
}

// Alternating edits can touch across a region without sharing a base line.
func overlap(a, b []hunk) bool {
	for len(a) > 0 && len(b) > 0 {
		if max(a[0].lo, b[0].lo) < min(a[0].hi, b[0].hi) {
			return true
		}
		if a[0].hi <= b[0].hi {
			a = a[1:]
		} else {
			b = b[1:]
		}
	}
	return false
}

// sameCell names a cell of a table with ids that both sides changed.
func (j *job) sameCell(r region) string {
	if j.comma == 0 {
		return ""
	}
	c := j.key()
	if c < 0 || r.from[inBase] == 0 {
		return ""
	}
	header := cells(j.all[inBase][0], j.comma)
	for i := r.from[inBase]; i < r.to[inBase]; i++ {
		was := cells(j.all[inBase][i], j.comma)
		id := strings.TrimSpace(was[c])
		o, inO := j.ids[inOurs][id]
		t, inT := j.ids[inTheirs][id]
		at := " (" + clean(header[c], 40) + " " + clean(id, 40) + ")"
		switch {
		case inO && inT && j.all[inOurs][o] == j.all[inTheirs][t]:
			continue
		case inO && !inT && j.all[inOurs][o] != j.all[inBase][i]:
			return "One side deleted row " + strconv.Itoa(o+1) + at + " and the other changed it."
		case !inO && inT && j.all[inTheirs][t] != j.all[inBase][i]:
			return "One side deleted the row with " + clean(header[c], 40) + " " + clean(id, 40) + " and the other changed it."
		case inO && inT && j.all[inOurs][o] != j.all[inBase][i] && j.all[inTheirs][t] != j.all[inBase][i]:
			mine, other := cells(j.all[inOurs][o], j.comma), cells(j.all[inTheirs][t], j.comma)
			for k, name := range header {
				if mine[k] != was[k] && other[k] != was[k] && mine[k] != other[k] {
					return "Both changed " + clean(name, 40) + " in row " + strconv.Itoa(o+1) + at + "."
				}
			}
			return "Both changed row " + strconv.Itoa(o+1) + at + "."
		}
	}
	for i := r.from[inOurs]; i < r.to[inOurs]; i++ {
		id := strings.TrimSpace(cells(j.all[inOurs][i], j.comma)[c])
		if _, was := j.ids[inBase][id]; !was {
			if t, both := j.ids[inTheirs][id]; both && j.all[inOurs][i] != j.all[inTheirs][t] {
				return "Both added " + clean(header[c], 40) + " " + clean(id, 40) + "."
			}
		}
	}
	return ""
}

// samePlace names the first place in a tree that both sides changed.
func (j *job) samePlace() string {
	var trees [3]*node
	for s := range trees {
		n, ok := j.tree(side(s))
		if !ok {
			return "One of the versions cannot be read as " + strings.ToUpper(j.kind.format) + "."
		}
		trees[s] = n
	}
	if j.kind.format == "yaml" && len(trees[0].kids) == 1 && len(trees[1].kids) == 1 && len(trees[2].kids) == 1 {
		return bothChanged(trees[0].kids[0], trees[1].kids[0], trees[2].kids[0], "")
	}
	return bothChanged(trees[0], trees[1], trees[2], "")
}

func bothChanged(base, ours, theirs *node, at string) string {
	below := func(name string) string {
		if said, err := strconv.Unquote(name); err == nil {
			name = said
		}
		if at != "" && !strings.HasPrefix(name, "[") {
			name = "." + name
		}
		return at + name
	}
	if base.kind == ours.kind && base.kind == theirs.kind {
		switch {
		case base.kind == mapping:
			a, b, was := ours.byKey(), theirs.byKey(), base.byKey()
			for i, key := range base.keys {
				o, t := a[key], b[key]
				switch {
				case o == nil && t != nil && t.sum != base.kids[i].sum, t == nil && o != nil && o.sum != base.kids[i].sum:
					return "One side deleted " + clean(below(key), 100) + " and the other changed it."
				case o != nil && t != nil && o.sum != base.kids[i].sum && t.sum != base.kids[i].sum && o.sum != t.sum:
					return bothChanged(base.kids[i], o, t, below(key))
				}
			}
			for _, key := range ours.keys {
				if was[key] == nil && b[key] != nil && a[key].sum != b[key].sum {
					return "Both added " + clean(below(key), 100) + "."
				}
			}
		case base.kind == list && len(base.kids) == len(ours.kids) && len(base.kids) == len(theirs.kids):
			for i, kid := range base.kids {
				if o, t := ours.kids[i], theirs.kids[i]; o.sum != kid.sum && t.sum != kid.sum && o.sum != t.sum {
					return bothChanged(kid, o, t, below("["+strconv.Itoa(i+1)+"]"))
				}
			}
		case base.kind == list && len(ours.kids) > len(base.kids) && len(theirs.kids) > len(base.kids) && at != "":
			return "Both added items to " + clean(at, 100) + "."
		}
	}
	switch {
	case at == "":
		return ""
	case slices.Contains([]shape{base.kind, ours.kind, theirs.kind}, scalar):
		return "Both changed " + clean(at, 100) + "."
	}
	return "Both changed something in " + clean(at, 100) + "."
}
