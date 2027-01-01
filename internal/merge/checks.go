package merge

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// check refuses results that git accepts though they cannot be right.
func (j *job) check(texts []string) string {
	j.texts = texts
	if why := j.meaning(); why != "" {
		return why
	}
	why := ""
	if slices.Equal(texts, j.all[inOurs]) || slices.Equal(texts, j.all[inTheirs]) { // one side holds all of the other
		if j.kind.family == data {
			why = j.checkData()
		}
		return why
	}
	j.block = j.parents(texts)
	checks := []func() string{j.counts, j.twice, j.flat}
	switch j.kind.family {
	case prose:
		if j.kind.format == "markdown" {
			checks = append(checks, j.markdownReferences, j.markdownCitations)
		}
	case table:
		checks = []func() string{j.counts, j.checkTable, j.flat}
	case records:
		checks = []func() string{j.counts, j.flat}
	case data:
		checks = []func() string{j.counts, j.twice, j.checkData}
	}
	for _, check := range checks {
		if why = check(); why != "" {
			return why
		}
	}
	if j.kind.valid != nil && !j.kind.valid(strings.Join(texts, "\n")) {
		return "Together the two edits cannot be read any more."
	}
	return ""
}

func (j *job) flat() string { return j.checkFields([4]*node{}) }

// fresh returns the lines of the result that only one side wrote, without blank ones.
func (j *job) fresh() (mine, other []int) {
	for i, l := range j.out {
		if s, ok := l.by(); ok && !blank(l.text) {
			if s == inOurs {
				mine = append(mine, i)
			} else {
				other = append(other, i)
			}
		}
	}
	return mine, other
}

// counts checks that every line is in the result as often as the two edits make
// it, under the same title. Otherwise something was moved by both, or what one
// side wrote is now under what the other side made of the title.
func (j *job) counts() string {
	versions := [4][]string{j.all[inBase], j.all[inOurs], j.all[inTheirs], j.texts}
	under := &j.under
	if f := j.kind.family; f == prose || f == settings || f == code || f == markup {
		several := false
		for _, all := range versions {
			tops := 0
			for _, level := range j.titles(all) {
				if level == 1 {
					tops++
				}
			}
			several = several || tops > 1
		}
		for s, all := range versions {
			j.spend(10 * size(all))
			under[s] = j.above(all, several)
		}
	} else {
		for s, all := range versions {
			under[s] = make([]uint64, len(all))
		}
	}
	var kept [3][]bool
	for s := range kept {
		kept[s] = make([]bool, len(j.all[s]))
	}
	number := map[uint64]*[4]int32{}
	tally := func(s, i int, text string) {
		text = strings.TrimSpace(text)
		if j.kind.format == "json" {
			text = strings.TrimSuffix(text, ",")
		}
		if telltale(text) {
			key := hash(under[s][i], text)
			n := number[key]
			if n == nil {
				n = new([4]int32)
				number[key] = n
			}
			n[s]++
		}
	}
	for i, l := range j.out {
		at := l.at
		if at[0] >= 0 && at[1] >= 0 && at[2] >= 0 && under[0][at[0]] == under[1][at[1]] && under[0][at[0]] == under[2][at[2]] && under[0][at[0]] == under[3][i] {
			for s := range kept {
				kept[s][at[s]] = true
			}
			continue
		}
		tally(3, i, l.text)
	}
	for s, all := range j.all {
		for i, text := range all {
			if !kept[s][i] {
				tally(s, i, text)
			}
		}
	}
	standing := j.kind.family == prose || j.kind.family == table || j.kind.family == records
	for _, n := range number {
		both := n[inOurs] + n[inTheirs] - n[inBase]
		low, high := both, both
		if n[inOurs] == n[inTheirs] {
			low, high = min(low, n[inOurs]), max(high, n[inOurs])
		}
		// Of several equal lines, both may have meant the same one.
		same := standing && n[inOurs] < n[inBase] && n[inTheirs] < n[inBase] && n[3] < min(n[inOurs], n[inTheirs])
		if n[3] >= low && n[3] <= high && !same {
			continue
		}
		if f := j.kind.family; f == code || f == markup || f >= table {
			return "Both moved the same text, or one side moved what the other changed."
		}
		return "One side renamed, moved or removed a title and the other changed what is under it."
	}
	return ""
}

// telltale reports whether a line says something, unlike a brace.
func telltale(text string) bool {
	return strings.ContainsFunc(text, func(r rune) bool {
		return r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r > 127
	})
}

// blocks gives every line a number for the lines that it is in, by indent.
func (j *job) blocks(all []string) []uint64 {
	in, sums := make([]uint64, len(all)), make([]uint64, len(all))
	for i, parent := range j.parents(all) {
		j.spend(10 + len(all[i]))
		if parent >= 0 {
			in[i] = sums[parent]
		}
		sums[i] = hash(in[i], strings.TrimSpace(all[i]))
	}
	return in
}

// parents gives every line the closest line above with a smaller indent, or -1.
func (j *job) parents(all []string) []int {
	parent := make([]int, len(all))
	var above []int
	for i, line := range all {
		parent[i] = -1
		if blank(line) {
			continue
		}
		for len(above) > 0 && indent(all[above[len(above)-1]]) >= indent(line) {
			above = above[:len(above)-1]
		}
		if len(above) > 0 {
			parent[i] = above[len(above)-1]
		}
		above = append(above, i)
	}
	return parent
}

// twice refuses two new things of one name, or one new thing in two places.
func (j *job) twice() string {
	mine, other := j.fresh()
	if len(mine) == 0 || len(other) == 0 {
		return ""
	}
	var levels []int
	if j.kind.family == prose {
		levels = j.titles(j.texts)
	}
	var blocks []uint64
	if j.kind.family == code {
		blocks = j.blocks(j.texts)
	}
	type name struct {
		block uint64
		text  string
	}
	names := func(i int) (all []name) {
		text := j.texts[i]
		j.spend(100 * len(text))
		var said []string
		if j.kind.family == prose {
			said = j.noteNames(text, levels[i])
		} else {
			said = j.kind.names(text)
		}
		block := j.under[inResult][i]
		if f := j.kind.family; f == code || f == markup {
			block = uint64(j.block[i]) + 2
		}
		if telltale(text) && j.kind.family != data && !(j.kind.family == code && attached.MatchString(text)) {
			whole := strings.TrimSpace(text)
			if j.kind.family == prose && bullet.MatchString(text) { // a task stays the same when it is done
				whole = strings.ToLower(strings.TrimRight(text[len(mark.FindString(text)):], ".! "))
				whole = strings.Join(slices.DeleteFunc(strings.Fields(whole), article.MatchString), " ")
			}
			said = append(said, "="+whole)
		}
		for _, text := range said {
			switch {
			case text == "":
			case text[0] == '@':
				all = append(all, name{0, text})
			default:
				all = append(all, name{block, text})
			}
		}
		if blocks != nil && definition.MatchString(text) {
			all = append(all, name{blocks[i], "=" + codeNames(text)[0]}) // of a block that is there twice
		}
		return all
	}
	known := map[name]bool{}
	for _, i := range mine {
		for _, n := range names(i) {
			known[n] = true
		}
	}
	for _, i := range other {
		for _, n := range names(i) {
			if known[n] && !(j.kind.family == code && j.standing(n.text, i)) {
				label := n.text
				if label[0] == '@' || label[0] == '=' || j.kind.family == code && label[0] == '0' {
					label = label[1:]
				}
				return "Both added \"" + clean(label, 40) + "\"."
			}
		}
	}
	return ""
}

// standing reports whether base has a line in the block of line i that says the
// same. Then a name is one that is set again and again.
func (j *job) standing(name string, i int) bool {
	j.spend(len(j.out))
	for k, l := range j.out {
		if l.at[inBase] >= 0 && j.block[k] == j.block[i] {
			j.spend(100 * len(l.text))
			if "="+strings.TrimSpace(l.text) == name || slices.Contains(codeNames(l.text), name) {
				return true
			}
		}
	}
	return false
}

var article = regexp.MustCompile(`^(?:a|an|the)$`)

var step = regexp.MustCompile(`^\s*\d+[.)]\s`)

var token = regexp.MustCompile(`[\p{L}\d][\p{L}\d.,:/_+-]*`)

// countedLine reports whether one line became the other by changing numbers.
// Dates, times and versions are not numbers here.
func countedLine(was, is string) bool {
	a, b := token.FindAllString(was, -1), token.FindAllString(is, -1)
	if len(a) != len(b) {
		return false
	}
	found := false
	for i := range a {
		if a[i] == b[i] {
			continue
		}
		if !changedNumber(strings.TrimRight(a[i], ".,:"), strings.TrimRight(b[i], ".,:")) {
			return false
		}
		found = true
	}
	return found
}

var amountOf = regexp.MustCompile(`^([^\x00-\x7f]*)(\d+(?:[.,]\d+)*)(\pL*)$`)

// changedNumber reports whether two words are other amounts of one thing.
func changedNumber(was, is string) bool {
	a, b := amountOf.FindStringSubmatch(was), amountOf.FindStringSubmatch(is)
	if a == nil || b == nil || a[1] != b[1] || a[3] != b[3] {
		return false
	}
	x, errX := strconv.ParseFloat(strings.ReplaceAll(a[2], ",", ""), 64)
	y, errY := strconv.ParseFloat(strings.ReplaceAll(b[2], ",", ""), 64)
	return errX == nil && errY == nil && x != y
}

// checkData compares the trees of all versions with that of the result.
func (j *job) checkData() string {
	var trees [4]*node
	for s := inBase; s <= inTheirs; s++ {
		n, ok := j.tree(s)
		if !ok {
			return "One of the versions cannot be read as " + strings.ToUpper(j.kind.format) + "."
		}
		trees[s] = n
	}
	text := strings.Join(j.texts, "\n") + "\n"
	var ok bool
	if trees[3], ok = j.parse(text); !ok {
		return "Together the two edits cannot be read as " + strings.ToUpper(j.kind.format) + " any more."
	}
	kept := func(s side) bool {
		return !slices.ContainsFunc(j.kind.whole, func(key string) bool { return !sameNode(trees[s].kid(key), trees[inResult].kid(key)) })
	}
	if !kept(inOurs) && !kept(inTheirs) {
		return "Both changed scripts or entry points, which may depend on each other."
	}
	// Every value is as often at its place as the two edits make it, and nothing is
	// at a place that one side emptied.
	values, places := map[uint64]*[4]int32{}, map[uint64]*[4]int32{}
	add := func(to map[uint64]*[4]int32, key uint64, s int) {
		if to[key] == nil {
			to[key] = new([4]int32)
		}
		to[key][s]++
	}
	lineEnd := `\n` // in values that are written with quotes
	if j.kind.format == "yaml" {
		lineEnd = "\n"
	}
	var walk func(n *node, path uint64, s int)
	walk = func(n *node, path uint64, s int) {
		add(places, path, s)
		if n.kind == scalar || len(n.kids) == 0 {
			for line := range strings.SplitSeq(n.value, lineEnd) { // of a script, for example
				add(values, hash(path, line), s)
			}
		}
		for i, kid := range n.kids {
			name := "[]"
			if n.kind == mapping {
				name = "." + n.keys[i]
			}
			if n.kind == list && !slices.ContainsFunc(kid.kids, func(n *node) bool { return n.kind != scalar || strings.Contains(n.value, lineEnd) }) {
				add(values, hash(kid.sum, "entry"), s) // wherever it is
			}
			walk(kid, hash(path, name), s)
		}
	}
	for s, n := range trees {
		walk(n, 0, s)
	}
	for _, n := range values {
		both := n[inOurs] + n[inTheirs] - n[inBase]
		if n[3] != both && !(n[inOurs] == n[inTheirs] && n[3] == n[inOurs]) {
			return "One side moved or renamed what the other changed."
		}
	}
	for _, n := range places {
		if n[inBase] > 0 && n[3] > 0 && (n[inOurs] == 0 || n[inTheirs] == 0) {
			return "One side renamed or removed a field and the other used it."
		}
	}
	return j.checkFields(trees)
}
