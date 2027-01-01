package merge

import (
	"maps"
	"slices"
	"strconv"
	"strings"
)

// rows turns the lines of a table into rows, since a quoted cell may hold line
// ends, and finds what separates the cells. Uneven rows leave j.comma unset.
func (j *job) rows() {
	width, single := 1, true
	var ends [3][]int
	for i := range len(j.kind.commas) {
		comma := j.kind.commas[i]
		at, n := j.rowEnds(comma, true)
		// A title alone on the first row can hide a whole table below it. Treat it
		// as one column only if every separator agrees.
		if single = single && n == 1; n > width && n <= 1000 || single && i == len(j.kind.commas)-1 {
			j.comma, width, ends = comma, n, at
		}
	}
	if slices.ContainsFunc(j.all[:], func(all []string) bool { return len(all) == 0 }) {
		j.comma = 0
		return
	}
	if j.comma == 0 {
		// A short row doesn't make the lines inside a quoted cell independent.
		// A title or multiline header may hide the delimiter. Only split
		// where every plausible delimiter ends a complete record.
		for i := range len(j.kind.commas) {
			at, n := j.rowEnds(j.kind.commas[i], false)
			if n == 0 {
				continue
			}
			for s, rows := range at {
				if ends[s] == nil {
					ends[s] = rows
					continue
				}
				k := 0
				for _, end := range ends[s] {
					for rows[0] < end {
						rows = rows[1:]
					}
					if rows[0] == end {
						ends[s][k] = end
						k++
					}
				}
				ends[s] = ends[s][:k]
			}
		}
		if ends[inBase] == nil {
			return
		}
	}
	for s, all := range j.all {
		rows, start := make([]string, len(ends[s])), 0
		for i, end := range ends[s] {
			rows[i], start = strings.Join(all[start:end], "\n"), end
		}
		j.all[s] = rows
	}
}

// rowEnds returns the row boundaries and first row's width, or zero for
// unclosed quotes or a width mismatch when uniform rows are required.
func (j *job) rowEnds(comma byte, uniform bool) (ends [3][]int, width int) {
	for s, all := range j.all {
		j.spend(2 * size(all))
		n, open := 1, false
		for i, line := range all {
			more, still := scan(line, comma, open)
			n += more
			if open = still; open {
				continue
			}
			if width == 0 {
				width = n
			}
			if uniform && n != width && !(n == 1 && line == "") {
				return ends, 0
			}
			ends[s], n = append(ends[s], i+1), 1
		}
		if open {
			return ends, 0
		}
	}
	return ends, width
}

// scan counts the separators in a line and reports whether a quoted cell goes on
// after it. A quote opens a cell only at its start.
func scan(line string, comma byte, open bool) (n int, still bool) {
	start := !open
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case open && c == '"' && i+1 < len(line) && line[i+1] == '"':
			i++
		case c == '"' && (open || start):
			open = !open
		case !open && c == comma:
			n++
		}
		start = !open && c == comma
	}
	return n, open
}

// cells cuts a row and takes the quotes off its cells.
func cells(row string, comma byte) (all []string) {
	for start := 0; start <= len(row); {
		end, open := start, start < len(row) && row[start] == '"'
		if open {
			end++
		}
		for ; end < len(row) && (open || row[end] != comma); end++ {
			if open && row[end] == '"' {
				if end+1 < len(row) && row[end+1] == '"' {
					end++
				} else {
					open = false
				}
			}
		}
		text := row[start:end]
		if len(text) > 1 && text[0] == '"' && text[len(text)-1] == '"' {
			text = strings.ReplaceAll(text[1:len(text)-1], `""`, `"`)
		}
		all = append(all, text)
		start = end + 1
	}
	return all
}

// key finds the column that holds ids: one that is called so, and in which every
// row of every version has a value of its own.
func (j *job) key() int {
	header := cells(j.all[inBase][0], j.comma)
	if j.all[inOurs][0] != j.all[inBase][0] || j.all[inTheirs][0] != j.all[inBase][0] {
		return -1
	}
	for c, name := range header {
		if !isID(name) || c > 0 && !idColumn(name) {
			continue
		}
		if j.ids = [3]map[string]int{}; j.identify(c) {
			return c
		}
	}
	return -1
}

func explicitID(name string) bool {
	return slices.Contains([]string{"id", "_id", "uuid", "guid"}, strings.ToLower(name))
}

// A table heading can be padded. Whitespace in a mapping key is significant.
func idColumn(name string) bool {
	return explicitID(strings.TrimSpace(name))
}

func rowID(name string) bool {
	name = strings.TrimSpace(name)
	return explicitID(name) || slices.Contains([]string{"key", "sku", "slug"}, strings.ToLower(name))
}

func isID(name string) bool {
	name = strings.TrimSpace(name)
	if rowID(name) {
		return true
	}
	for _, end := range []string{"_id", "_ID", "-id", " id", " ID", "Id", "ID"} {
		if strings.HasSuffix(name, end) {
			return true
		}
	}
	return false
}

func (j *job) identify(c int) bool {
	for s, rows := range j.all {
		j.ids[s] = make(map[string]int, len(rows))
		for i, row := range rows[1:] {
			j.spend(2 * len(row))
			if row == "" {
				return false
			}
			id := strings.TrimSpace(cells(row, j.comma)[c])
			if _, twice := j.ids[s][id]; twice || id == "" {
				return false
			}
			j.ids[s][id] = i + 1
		}
	}
	return true
}

// checkTable checks what lines of text alone do not show.
func (j *job) checkTable() string {
	merged := j.texts
	// check already accepted a result equal to one side. A new header
	// here would reinterpret edits from the other side, including deletions.
	if len(merged) == 0 || j.all[inBase][0] != merged[0] {
		return "One side changed the first row and the other changed rows below it."
	}
	if j.comma == 0 {
		return j.unevenIDs(merged)
	}
	header := cells(merged[0], j.comma)
	key := slices.IndexFunc(header, idColumn)
	if key < 0 && rowID(header[0]) {
		key = 0
	}
	if titledTable(header) && shared(j.columns(inOurs), j.columns(inTheirs)) > 0 {
		return "The labels are not in the first row, and both changed one column."
	}
	// A full header can still be followed by a row of units. Check each
	// writer's values against the units they saw when they wrote them.
	units := j.unitRow(merged)
	for s := inOurs; s <= inTheirs; s++ {
		seen := j.unitRow(j.all[s])
		if maps.Equal(units, seen) {
			continue
		}
		for c := range j.columns(s) {
			if seen[c] != units[c] {
				return "One side changed a unit and the other wrote a value in that column."
			}
		}
	}
	// When a column names the rows, different text can still describe the
	// same row. This applies even to ids that look like dates.
	name := func(i int) string {
		if key < 0 {
			return merged[i]
		}
		j.spend(2 * len(merged[i]))
		return strings.TrimSpace(cells(merged[i], j.comma)[key])
	}
	mine, other := j.fresh()
	seen := map[string]bool{}
	for _, i := range mine {
		seen[name(i)] = true
	}
	for _, i := range other {
		if seen[name(i)] {
			if key >= 0 {
				return "Both used the same row ID."
			}
			return "Both added the same row."
		}
	}
	return ""
}

func (j *job) unevenHeader(row string) (header []string, comma byte) {
	for i := range len(j.kind.commas) {
		if all := cells(row, j.kind.commas[i]); len(all) > len(header) {
			header, comma = all, j.kind.commas[i]
		}
	}
	return header, comma
}

// unevenIDs keeps the ids of a table apart whose rows differ in length.
func (j *job) unevenIDs(merged []string) string {
	header, comma := j.unevenHeader(merged[0])
	key := slices.IndexFunc(header, idColumn)
	if key < 0 && len(header) > 1 && rowID(header[0]) {
		key = 0
	}
	if key < 0 {
		return ""
	}
	id := func(i int) string {
		j.spend(5 * len(merged[i]))
		if row := cells(merged[i], comma); len(row) > key {
			return strings.TrimSpace(row[key])
		}
		return ""
	}
	mine, other := j.fresh()
	seen := map[string]bool{}
	for _, i := range mine {
		seen[id(i)] = true
	}
	for _, i := range other {
		if name := id(i); name != "" && seen[name] {
			return "Both used the same row ID."
		}
	}
	return ""
}

func (j *job) unitRow(rows []string) map[string]string {
	if len(rows) < 2 {
		return nil
	}
	j.spend(5 * len(rows[1]))
	row := cells(rows[1], j.comma)
	switch strings.ToLower(strings.TrimSpace(row[0])) {
	case "unit", "units":
		units := make(map[string]string, len(row)-1)
		for c := 1; c < len(row); c++ {
			units[strconv.Itoa(c)] = strings.TrimSpace(row[c])
		}
		return units
	}
	return nil
}

// titledTable reports whether the first row cannot be the labels of all columns. Then
// labels and units may be anywhere below it.
func titledTable(header []string) bool {
	known := map[string]bool{"": true}
	for _, name := range header[1:] {
		if name = strings.TrimSpace(name); known[name] {
			return true
		}
		known[name] = true
	}
	return false
}

// columns finds the columns in which a side wrote something.
func (j *job) columns(s side) map[string]bool {
	all := map[string]bool{}
	for _, h := range j.edits[s] {
		for i := h.from; i < h.to; i++ {
			j.spend(5 * len(j.all[s][i]))
			var was []string
			if h.hi-h.lo == h.to-h.from {
				was = cells(j.all[inBase][h.lo+i-h.from], j.comma)
			}
			for c, text := range cells(j.all[s][i], j.comma) {
				if !blank(text) && (c >= len(was) || was[c] != text) {
					all[strconv.Itoa(c)] = true
				}
			}
		}
	}
	return all
}
