package merge

import (
	"slices"
	"strings"
)

// job is one merge.
type job struct {
	kind  *kind
	left  int               // steps that may still be done
	all   [3][]string       // the lines of every version. In a table, its rows
	units [3][]int32        // the same as numbers: equal lines have equal ones
	open  [3]bool           // whether the last line has no line end
	onLF  bool              // cut split at LF and left any preceding CR in the line
	there [3][]int          // where a side has a line of base, or -1
	edits [3][]hunk         // what a side changed
	out   []line            // the result
	comma byte              // between cells
	ids   [3]map[string]int // rows of a table by their id
	trees [3]*node          // of the versions, for data
	texts []string          // the lines of the result
	under [4][]uint64       // what titles the lines of all versions and the result are below
	block []int             // the line that each of the result is in, by indent, or -1

	partial          bool     // a conflict takes theirs
	reverted, stayed []region // then: what only ours changed, and the conflicts
	spans            []Span   // where the conflicts are in the result
}

// line is a line of the result and where it is in every version, or -1.
type line struct {
	text string
	at   [3]int
}

// by returns the side that alone wrote a line.
func (l line) by() (side, bool) {
	switch {
	case l.at[inBase] >= 0 || l.at[inOurs] >= 0 && l.at[inTheirs] >= 0 || l.at[inOurs] < 0 && l.at[inTheirs] < 0:
		return 0, false
	case l.at[inOurs] >= 0:
		return inOurs, true
	}
	return inTheirs, true
}

// cut fills in the lines of all versions. The function that it returns makes a
// text of merged lines. Line ends are left out if all of them are CRLF. Otherwise
// a carriage return belongs to its line, as in git.
func (j *job) cut(v versions) (join func([]line) string) {
	end := "\r\n"
	for _, text := range v {
		if strings.Count(text, "\n") != strings.Count(text, end) {
			end = "\n"
		}
	}
	j.onLF = end == "\n"
	for s, text := range v {
		if text != "" {
			j.open[s] = !strings.HasSuffix(text, "\n")
			j.all[s] = strings.Split(strings.TrimSuffix(text, end), end)
		}
	}
	return func(merged []line) string {
		var text strings.Builder
		n := len(merged) * len(end)
		for _, l := range merged {
			n += len(l.text)
		}
		text.Grow(n)
		for i, l := range merged {
			text.WriteString(strings.ReplaceAll(l.text, "\n", end)) // a row can have several lines
			open := false
			for s, at := range l.at {
				open = open || at >= 0 && at == len(j.all[s])-1 && j.open[s]
			}
			if i < len(merged)-1 || !open {
				text.WriteString(end)
			}
		}
		return text.String()
	}
}

// hunk says that base[lo:hi] became side[from:to].
type hunk struct{ lo, hi, from, to int }

func (j *job) hunks(s side) []hunk {
	j.there[s] = j.align(j.units[inBase], j.units[s])
	var all []hunk
	h := hunk{}
	for i := 0; i <= len(j.there[s]); i++ {
		at := len(j.all[s])
		if i < len(j.there[s]) {
			if at = j.there[s][i]; at < 0 {
				continue
			}
		}
		if h.hi, h.to = i, at; h.lo < h.hi || h.from < h.to {
			all = append(all, h)
		}
		h = hunk{lo: i + 1, from: at + 1}
	}
	return all
}

// region is a part of base that both sides changed, and what each made of it.
type region struct{ from, to [3]int }

func (j *job) part(r region, s side) []string { return j.all[s][r.from[s]:r.to[s]] }

// keep adds the lines from base to the result, up to one that somebody changed.
func (j *job) keep(from, to int) {
	j.out = slices.Grow(j.out, to-from)
	for i := from; i < to; i++ {
		j.out = append(j.out, line{j.all[inBase][i], [3]int{i, j.there[inOurs][i], j.there[inTheirs][i]}})
	}
}

func (j *job) add(s side, from, to int) {
	for i := from; i < to; i++ {
		l := line{j.all[s][i], [3]int{-1, -1, -1}}
		l.at[s] = i
		j.out = append(j.out, l)
	}
}

// weave puts the edits of both sides into the result. Like git, it takes edits
// that touch each other for a conflict, unless they are the same.
func (j *job) weave() string {
	if j.appended() {
		return ""
	}
	if j.kind.family == table {
		j.rows()
	}
	number := map[string]int32{}
	for s, all := range j.all {
		j.units[s] = make([]int32, len(all))
		for i, text := range all {
			if j.open[s] && i == len(all)-1 {
				text += "\n"
			}
			id, ok := number[text]
			if !ok {
				id = int32(len(number))
				number[text] = id
			}
			j.units[s][i] = id
		}
	}
	j.edits = [3][]hunk{inOurs: j.hunks(inOurs), inTheirs: j.hunks(inTheirs)}
	left := j.edits
	at := 0
	for len(left[inOurs])+len(left[inTheirs]) > 0 {
		lo := len(j.all[inBase])
		for _, hunks := range left {
			if len(hunks) > 0 {
				lo = min(lo, hunks[0].lo)
			}
		}
		hi := lo
		var took [3][]hunk
		for grew := true; grew; {
			grew = false
			for s := inOurs; s <= inTheirs; s++ {
				if len(left[s]) > 0 && left[s][0].lo <= hi {
					hi = max(hi, left[s][0].hi)
					took[s], left[s] = append(took[s], left[s][0]), left[s][1:]
					grew = true
				}
			}
		}
		j.keep(at, lo)
		at = hi
		r := region{from: [3]int{inBase: lo}, to: [3]int{inBase: hi}}
		for s := inOurs; s <= inTheirs; s++ {
			if len(took[s]) > 0 {
				first, last := took[s][0], took[s][len(took[s])-1]
				r.from[s], r.to[s] = first.from-(first.lo-lo), last.to+(hi-last.hi)
			}
		}
		switch {
		case len(took[inTheirs]) == 0:
			j.reverted = append(j.reverted, r)
			j.add(inOurs, r.from[inOurs], r.to[inOurs])
		case len(took[inOurs]) == 0:
			j.add(inTheirs, r.from[inTheirs], r.to[inTheirs])
		case slices.Equal(j.units[inOurs][r.from[inOurs]:r.to[inOurs]], j.units[inTheirs][r.from[inTheirs]:r.to[inTheirs]]):
			if why := j.sameNumber(r); why != "" {
				return why
			}
			for i, text := range j.part(r, inOurs) {
				j.out = append(j.out, line{text, [3]int{-1, r.from[inOurs] + i, r.from[inTheirs] + i}})
			}
		case j.partial:
			first := len(j.out) + 1
			j.add(inTheirs, r.from[inTheirs], r.to[inTheirs])
			j.stayed, j.spans = append(j.stayed, r), append(j.spans, Span{first, len(j.out)})
		default:
			return j.clash(r, took)
		}
	}
	j.keep(at, len(j.all[inBase]))
	return ""
}

// sameNumber refuses a number that both sides changed to the same one. It may be
// a count or a total, and each side counted only its own changes.
func (j *job) sameNumber(r region) string {
	was, is := j.part(r, inBase), j.part(r, inOurs)
	// A heading and a separator can shift a count away from both ends.
	// Compare numeric lines in order as well as aligning the two ends.
	if len(was) != len(is) {
		old := 0
		for now, line := range is {
			if !strings.ContainsAny(line, "0123456789") {
				continue
			}
			for old < len(was) && !strings.ContainsAny(was[old], "0123456789") {
				old++
			}
			if old == len(was) {
				break
			}
			j.spend(20 * (len(was[old]) + len(line)))
			if countedLine(was[old], line) {
				return "Both changed the number on " + span(j.noun(), r.from[inOurs]+now+1, 0) + " in the same way."
			}
			old++
		}
	}
	n := min(len(was), len(is))
	for _, offset := range [2]int{0, len(is) - len(was)} {
		for i := range n {
			old, now := i+max(0, -offset), i+max(0, offset)
			j.spend(20 * (len(was[old]) + len(is[now])))
			if countedLine(was[old], is[now]) {
				return "Both changed the number on " + span(j.noun(), r.from[inOurs]+now+1, 0) + " in the same way."
			}
		}
		if len(was) == len(is) {
			break
		}
	}
	return ""
}
