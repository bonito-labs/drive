package merge

import (
	"bytes"
	"slices"
	"strings"
)

// Span is a run of lines, from 1. If Last is before First, no lines are there
// and First is the line that follows.
type Span struct{ First, Last int }

// Partial is Merge for taking a change back: theirs was edited from base, and
// ours is base without the change. Where both edited the same lines, theirs
// stays and kept says where. Only split prose. In code, a line that stays
// can depend on a change elsewhere, even when the two edits look unrelated.
func Partial(name string, base, ours, theirs []byte) (merged []byte, kept []Span, ok bool) {
	k := kindOf(name)
	if k == nil || k.family != prose {
		return nil, nil, false
	}
	var p parts
	woven, why := mergeInto(name, base, ours, theirs, &p)
	if why != "" || len(p.kept) == 0 {
		return nil, nil, false
	}
	// What can go has to pass the checks of an ordinary merge by itself.
	merged, why = merge(name, base, p.ours, theirs)
	return merged, p.kept, why == "" && bytes.Equal(merged, woven)
}

// parts are what Partial needs from a merge that goes on past conflicts.
type parts struct {
	ours []byte // ours without what conflicts
	kept []Span
}

// without returns base with what only ours changed.
func (j *job) without() (all []line) {
	at := 0
	add := func(s side, from, to int) {
		for i := from; i < to; i++ {
			l := line{j.all[s][i], [3]int{-1, -1, -1}}
			l.at[s] = i
			all = append(all, l)
		}
	}
	for _, r := range j.reverted {
		add(inBase, at, r.from[inBase])
		add(inOurs, r.from[inOurs], r.to[inOurs])
		at = r.to[inBase]
	}
	add(inBase, at, len(j.all[inBase]))
	return all
}

// separable rejects lines moved between regions and changes that would
// leave one side of a code fence behind.
func (j *job) separable(reverted, stayed []region) bool {
	all := slices.Concat(reverted, stayed)
	for _, s := range []side{inOurs, inTheirs} {
		if j.movedAway(all, s) {
			return false
		}
	}
	for i, r := range all {
		base := j.openFence(j.part(r, inBase))
		// Only ours changed a reverted region. It has no range in theirs.
		if base != j.openFence(j.part(r, inOurs)) ||
			i >= len(reverted) && base != j.openFence(j.part(r, inTheirs)) {
			return false
		}
	}
	return true
}

// openFence returns the unmatched fence marker, if any.
func (j *job) openFence(lines []string) string {
	open := ""
	for _, text := range lines {
		j.spend(len(text))
		t := strings.TrimRight(text, " \t\r")
		if f := fence.FindStringSubmatch(t); f != nil {
			if open == "" {
				open = f[1]
			} else if strings.HasPrefix(f[1], open) && len(t) == len(f[0]) {
				open = ""
			}
		}
	}
	return open
}

// movedAway reports whether a side took a line, of which base has one, from one
// region and put it in another.
func (j *job) movedAway(all []region, s side) bool {
	once := map[string]int{}
	for _, text := range j.all[inBase] {
		once[strings.TrimSpace(text)]++
	}
	from := map[string]int{}
	for i, r := range all {
		for _, text := range j.part(r, inBase) {
			if text = strings.TrimSpace(text); once[text] == 1 && telltale(text) {
				from[text] = i + 1
			}
		}
	}
	for i, r := range all {
		for _, text := range j.part(r, s) {
			if at := from[strings.TrimSpace(text)]; at != 0 && at != i+1 {
				return true
			}
		}
	}
	return false
}
