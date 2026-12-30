package merge

import (
	"maps"
	"regexp"
	"slices"
	"strings"
)

// Rules for edits that git can combine line by line though a person has to
// choose. Each looks at what the two sides did to base, so the order of the sides
// says nothing.
var meanings = []func(*job) string{
	(*job).movedAndRemoved,
	(*job).reordered,
	(*job).underAnother,
	(*job).replaced,
	(*job).divided,
	(*job).relabelled,
	(*job).boldTitles,
	(*job).totals,
	(*job).countedTwice,
	(*job).usedAfterRemoval,
	(*job).renumberedSections,
}

func (j *job) meaning() string {
	// Lines that were only added at the end of a log are not aligned with base.
	if j.there[inOurs] == nil {
		return ""
	}
	for _, rule := range meanings {
		if why := rule(j); why != "" {
			return why
		}
	}
	return ""
}

func (s side) other() side { return inOurs + inTheirs - s }

// added says which lines of a side are not lines of base.
func (j *job) added(s side) []bool {
	new := make([]bool, len(j.all[s]))
	for i := range new {
		new[i] = true
	}
	for _, at := range j.there[s] {
		if at >= 0 {
			new[at] = false
		}
	}
	return new
}

// identity is what stays of an entry when it is moved and edited: its id or name,
// or else its words.
func (j *job) identity(line string) (key, words string) {
	switch j.kind.family {
	case table:
		if all := cells(line, j.separator()); len(all) > 1 {
			return strings.TrimSpace(all[0]), ""
		}
	case records:
		if n, ok := parseJSON(line); ok {
			for i, name := range n.keys {
				if explicitID(plain(name)) {
					return plain(n.kids[i].value), ""
				}
			}
		}
		return strings.TrimSpace(line), ""
	case settings, pins:
		if names := j.kind.names(line); len(names) > 0 {
			return names[0], ""
		}
	case prose:
		if tableRow.MatchString(line) {
			return tableCells(line)[0], ""
		}
	}
	all := token.FindAllString(strings.ToLower(line[len(mark.FindString(line)):]), -1)
	for i := range all {
		all[i] = strings.TrimRight(all[i], ".,:")
	}
	return "", strings.Join(all, " ")
}

// movedAndRemoved refuses when both took a line away from where it was and one of
// them put it somewhere else: the other deleted it.
func (j *job) movedAndRemoved() string {
	if j.kind.family == data {
		return ""
	}
	var gone []int
	for i := range j.all[inBase] {
		if j.there[inOurs][i] < 0 && j.there[inTheirs][i] < 0 && telltale(j.all[inBase][i]) {
			gone = append(gone, i)
		}
	}
	if len(gone) == 0 {
		return ""
	}
	if f := j.kind.family; f == code || f == markup {
		return j.movedWhole(gone)
	}
	often := map[string]int{}
	for _, text := range j.all[inBase] {
		if key, _ := j.identity(text); key != "" {
			often[key]++
		}
	}
	// A line keeps its first words when it is edited: "call Bo" and "call Bo today".
	wanted := map[string]bool{}
	for _, i := range gone {
		if _, words := j.identity(j.all[inBase][i]); words != "" {
			wanted[words] = true
		}
	}
	var keys, lines [3]map[string]bool
	for s := inOurs; s <= inTheirs; s++ {
		keys[s], lines[s] = map[string]bool{}, map[string]bool{}
		new := j.added(s)
		for i, text := range j.all[s] {
			if !new[i] || !telltale(text) {
				continue
			}
			key, words := j.identity(text)
			if key != "" {
				keys[s][key] = true
				continue
			}
			for end := 1; end <= len(words); end++ {
				if (end == len(words) || words[end] == ' ' && strings.Contains(words[:end], " ")) && wanted[words[:end]] {
					lines[s][words[:end]] = true
				}
			}
		}
	}
	for _, i := range gone {
		key, words := j.identity(j.all[inBase][i])
		var has [3]bool
		for s := inOurs; s <= inTheirs; s++ {
			if key != "" {
				has[s] = often[key] == 1 && keys[s][key]
			} else {
				has[s] = lines[s][words]
			}
		}
		if has[inOurs] != has[inTheirs] {
			return "One side deleted " + span(j.noun(), i+1, 0) + " and the other moved it."
		}
	}
	return ""
}

// movedWhole is movedAndRemoved for code and markup, where many lines share their
// words. Only a line that base has once, and that is otherwise the same, is known.
func (j *job) movedWhole(gone []int) string {
	var often [3]map[string]int
	for s, all := range j.all {
		often[s] = make(map[string]int, len(all))
		for _, text := range all {
			often[s][strings.TrimSpace(text)]++
		}
	}
	for _, i := range gone {
		text := strings.TrimSpace(j.all[inBase][i])
		if often[inBase][text] == 1 && (often[inOurs][text] == 0) != (often[inTheirs][text] == 0) {
			return "One side deleted " + span(j.noun(), i+1, 0) + " and the other moved it."
		}
	}
	return ""
}

// reordered refuses when one side only put lines in another order and the other
// changed one of those between them.
func (j *job) reordered() string {
	for s := inOurs; s <= inTheirs; s++ {
		a, b := j.units[inBase], j.units[s]
		if len(a) != len(b) || slices.Equal(a, b) || !slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b))) {
			continue
		}
		first, last := 0, len(a)-1
		for a[first] == b[first] {
			first++
		}
		for a[last] == b[last] {
			last--
		}
		for i := first; i <= last; i++ {
			if j.there[s.other()][i] < 0 {
				return "One side sorted or swapped lines and the other changed what is among them."
			}
		}
	}
	return ""
}

var condition = regexp.MustCompile(`^\s*(?:\}\s*)?(?:else\s+)?(?:if|elif|unless|while|until|case|when)\b`)

// underAnother refuses when a line that one side wrote now stands below another
// line than it was written below: a block that was split, or a condition that was
// turned around.
func (j *job) underAnother() string {
	if f := j.kind.family; f != code && f != data && f != prose {
		return ""
	}
	above := j.parents(j.texts)
	stands := map[string]bool{}
	for _, text := range j.texts {
		stands[text] = true
	}
	var parents [3][]int
	var new [3][]bool
	for s := inOurs; s <= inTheirs; s++ {
		parents[s], new[s] = j.parents(j.all[s]), j.added(s)
	}
	for i, l := range j.out {
		s, ok := l.by()
		if !ok || !telltale(l.text) || !new[s][l.at[s]] {
			continue
		}
		was, is := "", ""
		if p := parents[s][l.at[s]]; p >= 0 {
			was = j.all[s][p]
		}
		if p := above[i]; p >= 0 {
			is = j.texts[p]
		}
		if was == is {
			continue
		}
		moved := was != "" && stands[was] && (j.kind.family == code || j.kind.family == data)
		if moved || j.kind.family == code && (condition.MatchString(was) || condition.MatchString(is)) {
			return "What one side wrote would be below another line than it was written below."
		}
	}
	return ""
}

// replaced refuses when one side gave a record another name and the other
// changed what is in it.
func (j *job) replaced() string {
	if j.kind.family != data {
		return ""
	}
	var trees [3]*node
	for s := range trees {
		n, ok := j.tree(side(s))
		if !ok {
			return ""
		}
		trees[s] = n
	}
	named := func(n *node) string {
		for _, key := range []string{"name", "id"} {
			for _, at := range []*node{n, n.kid("metadata"), n.kid(`"metadata"`)} {
				if at == nil {
					continue
				}
				for _, k := range []string{key, `"` + key + `"`} {
					if v := at.kid(k); v != nil && v.kind == scalar {
						return v.value
					}
				}
			}
		}
		return ""
	}
	var walk func(base, ours, theirs *node, depth int) bool
	walk = func(base, ours, theirs *node, depth int) bool {
		if base == nil || ours == nil || theirs == nil || ours.sum == base.sum || theirs.sum == base.sum || ours.sum == theirs.sum {
			return false
		}
		if was := named(base); was != "" {
			if a, b := named(ours), named(theirs); a != b && (a == was || b == was) {
				return true
			}
		}
		switch {
		case depth == 0:
		case base.kind == mapping && ours.kind == mapping && theirs.kind == mapping:
			a, b := ours.byKey(), theirs.byKey()
			for i, key := range base.keys {
				if walk(base.kids[i], a[key], b[key], depth-1) {
					return true
				}
			}
		case base.kind == list && len(base.kids) == len(ours.kids) && len(base.kids) == len(theirs.kids):
			for i := range base.kids {
				if walk(base.kids[i], ours.kids[i], theirs.kids[i], depth-1) {
					return true
				}
			}
		}
		return false
	}
	if walk(trees[0], trees[1], trees[2], 8) {
		return "One side renamed an entry and the other changed what is in it."
	}
	return ""
}

var listed = regexp.MustCompile(`^(\s*)(?:[-*+•]|\d+[.)])\s+\S`)

// separator is what separates the cells of a table, also if its rows do not all
// have the same number of them.
func (j *job) separator() byte {
	if j.comma != 0 {
		return j.comma
	}
	best, most := byte(','), 0
	for i := range len(j.kind.commas) {
		n := 0
		for _, line := range j.all[inBase] {
			n += strings.Count(line, j.kind.commas[i:i+1])
		}
		if n > most {
			best, most = j.kind.commas[i], n
		}
	}
	return best
}

// entries returns what says of a line whether it is one of a list or a table: 1,
// or 0 if it is blank, or -1 if it is something else.
func (j *job) entries() func(line string) int {
	var comma byte
	width := 0
	if j.kind.family == table {
		comma = j.separator()
		for _, line := range j.all[inBase] {
			n, _ := scan(line, comma, false)
			width = max(width, n+1)
		}
	}
	return func(line string) int {
		if blank(line) {
			return 0
		}
		switch j.kind.family {
		case table:
			n, _ := scan(line, comma, false)
			_, rest, _ := strings.Cut(line, string(comma))
			alone := width > 2 && strings.Trim(rest, string(comma)+` "`) == ""
			if telltale(line) && !strings.HasPrefix(line, "#") && n+1 == width && !alone {
				return 1
			}
		case prose:
			if tableRow.MatchString(line) {
				row := tableCells(line)
				if len(row) < 2 || slices.ContainsFunc(row[1:], func(c string) bool { return c != "" }) {
					return 1
				}
			} else if listed.MatchString(line) {
				return 1
			}
		case data:
			if strings.HasPrefix(strings.TrimSpace(line), "- ") {
				return 1
			}
		}
		return -1
	}
}

// divides reports whether line i stands between two entries and is none, as a
// heading of a group does.
func (j *job) divides(all []string, is func(string) int, i int) bool {
	if is(all[i]) >= 0 {
		return false
	}
	if j.kind.family == data && !strings.HasPrefix(strings.TrimSpace(all[i]), "#") {
		return false
	}
	before, after := i-1, i+1
	for before >= 0 && is(all[before]) == 0 {
		before--
	}
	for after < len(all) && is(all[after]) == 0 {
		after++
	}
	return before >= 0 && after < len(all) && is(all[before]) == 1 && is(all[after]) == 1 && indent(all[i]) <= indent(all[after])
}

// divided refuses when one side put or took away a heading in the middle of a
// list and the other added an entry below that place.
func (j *job) divided() string {
	f := j.kind.family
	if f != prose && f != table && (f != data || j.kind.format != "yaml") {
		return ""
	}
	is := j.entries()
	entry := func(line string) bool { return is(line) == 1 }
	other := func(line string) bool { return is(line) < 0 }
	for s := inOurs; s <= inTheirs; s++ {
		all, new := j.all[s], j.added(s)
		// The places in base below which the entries have another heading now.
		var below []int
		next := len(j.all[inBase])
		from := make([]int, len(all))
		for i := range from {
			from[i] = -1
		}
		for i, at := range j.there[s] {
			if at >= 0 {
				from[at] = i
			}
		}
		for i := len(all) - 1; i >= 0; i-- {
			if from[i] >= 0 {
				next = from[i]
			} else if new[i] && next < len(j.all[inBase]) && j.divides(all, is, i) && !j.replaces(s, i) {
				below = append(below, next)
			}
		}
		for i := range j.all[inBase] {
			if j.there[s][i] < 0 && j.there[s.other()][i] >= 0 && j.divides(j.all[inBase], is, i) && !j.rewritten(s, i) {
				below = append(below, i+1)
			}
		}
		if len(below) == 0 {
			continue
		}
		first := slices.Min(below)
		t := s.other()
		for _, h := range j.edits[t] {
			if h.hi < first || h.hi-h.lo >= h.to-h.from || !slices.ContainsFunc(j.all[t][h.from:h.to], entry) {
				continue
			}
			j.spend(h.lo - first)
			if h.lo <= first || !slices.ContainsFunc(j.all[inBase][first:h.lo], other) {
				return "One side divided a list and the other added to it."
			}
		}
	}
	return ""
}

// replaces reports whether line i of a side stands for a line of base.
func (j *job) replaces(s side, i int) bool {
	j.spend(len(j.edits[s]))
	return slices.ContainsFunc(j.edits[s], func(h hunk) bool { return h.from <= i && i < h.to && h.to-h.from <= h.hi-h.lo })
}

// rewritten reports whether line i of base has another line in its place.
func (j *job) rewritten(s side, i int) bool {
	j.spend(len(j.edits[s]))
	return slices.ContainsFunc(j.edits[s], func(h hunk) bool { return h.lo <= i && i < h.hi && h.hi-h.lo <= h.to-h.from })
}

var amount = regexp.MustCompile(`^[-+]?\s*\pS?\s*\d[\d.,' ]*\s*(?:%|\pS)?$`)

var dayOrMonth = regexp.MustCompile(`(?i)^\s*(?:mon|tue|tues|wed|thu|thur|thurs|fri|sat|sun|(?:mon|tues|wednes|thurs|fri|satur|sun)day|` +
	`jan|feb|mar|apr|may|jun|jul|aug|sep|sept|oct|nov|dec|january|february|march|april|june|july|august|september|october|november|december)\.?\s*$`)

// relabelled refuses when one side changed a label below the first row, such as a
// unit or a day, and the other wrote below it in that column. A row of labels has
// no amounts, and below it a column holds only amounts or nothing. If the first
// row names every column, only the second row can be more labels, and only above
// amounts.
func (j *job) relabelled() string {
	if j.kind.family != table || len(j.all[inBase]) < 3 {
		return ""
	}
	comma := j.separator()
	base := j.all[inBase]
	titled := j.comma == 0 || titledTable(cells(base[0], comma))
	isAmount := func(cell string) bool { return amount.MatchString(strings.TrimSpace(cell)) }
	var rows [][]string // the cells of base, read once
	for s := inOurs; s <= inTheirs; s++ {
		for _, h := range j.edits[s] {
			if h.hi-h.lo != h.to-h.from {
				continue
			}
			for r := max(h.lo, 1); r < h.hi; r++ {
				was := cells(base[r], comma)
				// A row that calls itself the units is checkTable's.
				if slices.ContainsFunc(was, isAmount) || r == 1 && j.unitRow(base) != nil {
					continue
				}
				is := cells(j.all[s][h.from+r-h.lo], comma)
				for c := range min(len(was), len(is)) {
					// A day or a month that became another one names a column also far down
					// and above empty cells.
					calendar := dayOrMonth.MatchString(was[c]) && dayOrMonth.MatchString(is[c])
					if was[c] == is[c] || blank(was[c]) || blank(is[c]) || !titled && r != 1 && !calendar {
						continue
					}
					if rows == nil {
						rows = make([][]string, len(base))
						for i, line := range base {
							j.spend(5 * len(line))
							rows[i] = cells(line, comma)
						}
					}
					amounts, words := 0, false
					for _, row := range rows[r+1:] {
						j.spend(10)
						if c < len(row) && !blank(row[c]) {
							if words = !isAmount(row[c]); words {
								break
							}
							amounts++
						}
					}
					if !words && (titled || calendar || amounts > 0) && j.wrote(s.other(), comma, c, r) {
						return "One side changed a label or a unit and the other wrote below it."
					}
				}
			}
		}
	}
	return ""
}

// wrote reports whether a side wrote a cell in column c below row r of base.
func (j *job) wrote(s side, comma byte, c, r int) bool {
	for _, h := range j.edits[s] {
		for i := h.from; i < h.to; i++ {
			j.spend(5 * len(j.all[s][i]))
			at, was := h.hi, []string(nil)
			if h.hi-h.lo == h.to-h.from {
				at = h.lo + i - h.from
				was = cells(j.all[inBase][at], comma)
			}
			if at <= r {
				continue
			}
			if row := cells(j.all[s][i], comma); c < len(row) && !blank(row[c]) && (c >= len(was) || was[c] != row[c]) {
				return true
			}
		}
	}
	return false
}

var bold = regexp.MustCompile(`^\s*(?:\*\*[^*]+\*\*|__[^_]+__)\s*:?\s*$`)

// boldTitles refuses when one side renamed a title in bold that has a paragraph
// and then a list or table, and the other added to that.
func (j *job) boldTitles() string {
	if j.kind.family != prose {
		return ""
	}
	base := j.all[inBase]
	entry := func(line string) bool { return listed.MatchString(line) || tableRow.MatchString(line) }
	// next returns the first line from i on that is not blank.
	next := func(i int) int {
		for i < len(base) && blank(base[i]) {
			i++
		}
		return i
	}
	for s := inOurs; s <= inTheirs; s++ {
		for _, h := range j.edits[s] {
			if h.hi-h.lo != 1 || h.to-h.from != 1 || !bold.MatchString(base[h.lo]) ||
				digits.ReplaceAllString(base[h.lo], "") == digits.ReplaceAllString(j.all[s][h.from], "") {
				continue
			}
			i := next(h.lo + 1)
			if i == len(base) || entry(base[i]) || bold.MatchString(base[i]) {
				continue
			}
			for i < len(base) && !blank(base[i]) && !entry(base[i]) {
				i++
			}
			first := next(i)
			end := first
			for end < len(base) && entry(base[end]) {
				end++
			}
			j.spend(end - h.lo + len(j.edits[s.other()]))
			if end > first && slices.ContainsFunc(j.edits[s.other()], func(o hunk) bool { return o.from < o.to && o.lo > first && o.hi <= end }) {
				return "One side changed a title and the other added below it."
			}
		}
	}
	return ""
}

var totalWord = regexp.MustCompile(`(?i)total|sum`)

var total = regexp.MustCompile(`(?i)^\W*(?:grand |sub)?(?:total|sum)\W*$`)

// totals refuses when both changed numbers of a table with a total and neither
// wrote the total again.
func (j *job) totals() string {
	var row func(string) []string
	switch j.kind.family {
	case table:
		comma := j.separator()
		row = func(line string) []string { return cells(line, comma) }
	case prose:
		row = func(line string) []string {
			if !tableRow.MatchString(line) {
				return nil
			}
			return tableCells(line)
		}
	default:
		return ""
	}
	base := j.all[inBase]
	for i, line := range base {
		if j.kind.family == prose && !strings.Contains(line, "|") || !totalWord.MatchString(line) {
			continue
		}
		all := row(line)
		if j.there[inOurs][i] < 0 || j.there[inTheirs][i] < 0 || !slices.ContainsFunc(all, total.MatchString) || !strings.ContainsAny(line, "0123456789") {
			continue
		}
		first := i
		for first > 0 && row(base[first-1]) != nil {
			first--
		}
		j.spend(i - first + len(j.edits[inOurs]) + len(j.edits[inTheirs]))
		counted := 0
		for s := inOurs; s <= inTheirs; s++ {
			if slices.ContainsFunc(j.edits[s], func(h hunk) bool {
				return h.lo >= first && h.lo <= i && slices.ContainsFunc(append(slices.Clone(base[h.lo:h.hi]), j.all[s][h.from:h.to]...), func(l string) bool { return strings.ContainsAny(l, "0123456789") })
			}) {
				counted++
			}
		}
		if counted == 2 {
			return "Both changed what a total counts, and neither wrote the new total."
		}
	}
	return ""
}

var count = regexp.MustCompile(`(?i)(?:^|\s)(?:\d+|one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve)(?:[\s,:;!?]|\.(?:\s|$)|$)`)

// countedTwice refuses when both rewrote a line with a count in the same way and
// each added an entry of its own: the count has only one of the two.
func (j *job) countedTwice() string {
	if j.kind.family != prose {
		return ""
	}
	mine, other := j.fresh()
	entry := func(i int) bool { return listed.MatchString(j.texts[i]) || tableRow.MatchString(j.texts[i]) }
	if !slices.ContainsFunc(mine, entry) || !slices.ContainsFunc(other, entry) {
		return ""
	}
	for _, l := range j.out {
		if l.at[inBase] >= 0 || l.at[inOurs] < 0 || l.at[inTheirs] < 0 || listed.MatchString(l.text) {
			continue
		}
		for _, h := range j.edits[inOurs] {
			i := h.lo + l.at[inOurs] - h.from
			if h.from <= l.at[inOurs] && l.at[inOurs] < h.to && i < h.hi && count.MatchString(j.all[inBase][i]) && !listed.MatchString(j.all[inBase][i]) {
				return "Both rewrote a line with a count in the same way, and each added something else."
			}
		}
	}
	return ""
}

var (
	longName = regexp.MustCompile(`[\pL_][\pL\d_]{3,}`)
	filePath = regexp.MustCompile(`[\w.-]+(?:/[\w.-]+)+`)
	keyed    = regexp.MustCompile(`^\s*(?:-\s+)?([\pL_][\w-]{3,})\s*=`)
)

// usedAfterRemoval refuses when one side took away every import, definition or
// mention of a path, and the other added a line that uses it.
func (j *job) usedAfterRemoval() string {
	if f := j.kind.family; f != code && f != data {
		return ""
	}
	for s := inOurs; s <= inTheirs; s++ {
		gone := map[string]bool{}
		for i, line := range j.all[inBase] {
			if j.there[s][i] >= 0 {
				continue
			}
			for _, path := range filePath.FindAllString(line, -1) {
				gone[path] = true
			}
			if imports.MatchString(line) {
				for _, name := range longName.FindAllString(module.ReplaceAllString(quotes.ReplaceAllString(line, ""), " "), -1) {
					if !importWord[name] {
						gone[name] = true
					}
				}
			} else if m := definition.FindStringSubmatch(line); m != nil && len(m[2]) > 3 && m[1] == "" {
				gone[m[2]] = true
			} else if m := keyed.FindStringSubmatch(line); m != nil && j.kind.format == "toml" {
				gone[m[1]] = true
			}
		}
		if len(gone) == 0 {
			continue
		}
		for _, line := range j.all[s] {
			if len(gone) == 0 {
				break
			}
			for _, name := range slices.Concat(longName.FindAllString(line, -1), filePath.FindAllString(line, -1)) {
				delete(gone, name)
			}
		}
		t := s.other()
		new := j.added(t)
		for i, line := range j.all[t] {
			if !new[i] || len(gone) == 0 {
				continue
			}
			for _, name := range slices.Concat(longName.FindAllString(line, -1), filePath.FindAllString(line, -1)) {
				if gone[name] {
					return "One side removed \"" + clean(name, 40) + "\" and the other added a use of it."
				}
			}
		}
	}
	return ""
}

var (
	numberedTitle = regexp.MustCompile(`^ {0,3}#{1,6}[ \t]+(\d+(?:\.\d+)*)[.):]?[ \t]+(.*?)[ \t#]*$`)
	sectionCite   = regexp.MustCompile(`(?i)(?:\b(?:section|chapter|clause)\s+|§\s*)(\d+(?:\.\d+)*)`)
)

// renumberedSections refuses when one side gave a number to another heading, or
// took its heading away, and the other referred to the section of that number.
func (j *job) renumberedSections() string {
	if j.kind.format != "markdown" {
		return ""
	}
	// Most files number no heading, and then there is no more to read.
	if !slices.ContainsFunc(j.all[inBase], func(line string) bool {
		return strings.HasPrefix(strings.TrimLeft(line, " "), "#") && numberedTitle.MatchString(line)
	}) {
		return ""
	}
	read := func(all []string) (titles map[string]string, cited map[string]int) {
		titles, cited = map[string]string{}, map[string]int{}
		for i, level := range j.titles(all) {
			j.spend(5 * len(all[i]))
			if level > 0 {
				if m := numberedTitle.FindStringSubmatch(all[i]); m != nil {
					titles[m[1]] = strings.ToLower(m[2])
					continue
				}
			}
			for _, m := range sectionCite.FindAllStringSubmatch(all[i], -1) {
				cited[m[1]]++
			}
		}
		return titles, cited
	}
	base, before := read(j.all[inBase])
	if len(base) == 0 {
		return ""
	}
	var titles [3]map[string]string
	var cited [3]map[string]int
	for s := inOurs; s <= inTheirs; s++ {
		titles[s], cited[s] = read(j.all[s])
	}
	for s := inOurs; s <= inTheirs; s++ {
		used := map[string]bool{}
		for _, title := range titles[s] {
			used[title] = true
		}
		t := s.other()
		for _, number := range slices.Sorted(maps.Keys(base)) {
			title, now := base[number], titles[s][number]
			// A heading that only got other words keeps its number.
			moved := now != title && (now == "" || used[title])
			if moved && cited[t][number] > before[number] {
				return "One side renumbered section " + number + " and the other referred to it."
			}
		}
	}
	return ""
}
