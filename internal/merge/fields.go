package merge

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// fields watches what the records of a file say in each field. Where every
// record of all versions had a value of its own, as ids and ports do, or a
// greater one than the record before, as times do, this has to stay so.
type fields struct {
	job  *job
	all  map[uint64]*field
	seen map[uint64]byte // in which versions a field has a value
	list []*field
	ids  map[uint64]*[4]int // how often each record's own id is there

	notes map[string]note // by line, as most lines are in every version
}

// note is the number that a line of prose has, such as #12, if any.
type note struct {
	key      uint64
	name, id string
}

type field struct {
	name    string
	records [4]int
	last    [4]string
	twice   byte // the versions that have some value twice
	falls   byte // the versions in which the values do not go up
}

const inResult = 3

// add tells of one value. Fields in which the order of records says nothing
// are not ordered.
func (f *fields) add(s int, id uint64, name, value string, ordered bool) {
	f.job.spend(60 + len(value))
	c := f.all[id]
	if c == nil {
		c = &field{name: name}
		f.all[id] = c
		f.list = append(f.list, c)
	}
	version := byte(1) << s
	if c.records[s]++; !ordered || c.records[s] > 1 && !goesUp(c.last[s], value) {
		c.falls |= version
	}
	c.last[s] = value
	if value == "" || value == "null" || value == "~" {
		return
	}
	if value[0] >= '0' && value[0] <= '9' && onlyDate.MatchString(value) {
		return
	}
	key := hash(id, same(value))
	if f.seen[key]&version != 0 {
		c.twice |= version
	}
	f.seen[key] |= version
}

// own counts the ids of records, since one that was there twice before must
// not hide one that both writers added.
func (f *fields) own(s int, value string) {
	if value == "" || value == "null" || value == "~" {
		return
	}
	key := hash(0, same(value))
	if f.ids[key] == nil {
		f.ids[key] = new([4]int)
	}
	f.ids[key][s]++
}

func (f *fields) check(least int) string {
	for _, n := range f.ids {
		if n[inResult] > 1 && n[inResult] > max(n[inBase], n[inOurs], n[inTheirs]) {
			return "Both used the same record ID."
		}
	}
	for _, c := range f.list {
		if c.records[inBase] < least {
			continue
		}
		if c.twice == 1<<inResult {
			return "Both wrote the same " + clean(c.name, 40) + "."
		}
		if c.falls == 1<<inResult && min(c.records[inOurs], c.records[inTheirs]) > 1 {
			return "Together the entries are not in the order of their " + clean(c.name, 40) + " any more."
		}
	}
	return ""
}

var (
	onlyDate = regexp.MustCompile(`^\d{4}[-/.]\d\d?[-/.]\d\d?$|^\d\d?[-/.]\d\d?[-/.]\d{2,4}$`)
	isoTime  = regexp.MustCompile(`^\d{4}-\d\d-\d\d(?:[T ]\d\d:\d\d.*)?$|^\d\d:\d\d(?::\d\d)?(?:[.,]\d+)?$|^1\d{9}(?:\d{3})?(?:\.\d+)?$`)
	paddedID = regexp.MustCompile(`^\pL{0,5}[-_#]?0\d{0,17}$`)
)

// same is a value as people read it: without case and what cannot be seen.
func same(value string) string {
	value = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, norm.NFC.String(strings.ToLower(value)))
	// A padded ID has only one run of digits, starting at the first zero.
	if i := strings.IndexByte(value, '0'); i >= 0 && paddedID.MatchString(value) {
		return value[:i] + strings.TrimLeft(value[i:], "0")
	}
	return value
}

func goesUp(last, value string) bool {
	if isoTime.MatchString(last) && isoTime.MatchString(value) {
		return last <= value
	}
	a, errA := strconv.ParseFloat(last, 64)
	b, errB := strconv.ParseFloat(value, 64)
	return errA == nil && errB == nil && a <= b
}

// record adds a value of a tree with all that is in it.
func (f *fields) record(s int, id uint64, name string, n *node, depth int, ordered bool) {
	if n.kind == scalar {
		value := plain(n.value)
		f.add(s, id, name, value, ordered)
		if depth == 1 && explicitID(name) {
			f.own(s, value)
		}
		// "LOG=debug" and "8080:80" in a list begin with a name.
		if first := named.FindStringSubmatch(value); first != nil && name == "entry" {
			f.add(s, hash(id, "="), name, first[1], false)
		}
		return
	}
	if depth == 4 {
		return
	}
	for i, kid := range n.kids {
		if n.kind == mapping {
			f.record(s, hash(id, "."+n.keys[i]), plain(n.keys[i]), kid, depth+1, ordered)
		} else {
			f.record(s, hash(id, "[]"), "entry", kid, depth+1, false)
		}
	}
}

var named = regexp.MustCompile(`^([^\s:=/]+)(?:=|:[^/])`)

// plain is a scalar without what the parsers write to it.
func plain(value string) string {
	if strings.HasPrefix(value, "!!") {
		_, value, _ = strings.Cut(strings.TrimSuffix(value, " &"), " ")
	}
	return strings.Trim(value, `"`)
}

// tree adds the elements of all lists, and the members of the mappings that hold
// things of one kind.
func (f *fields) tree(s int, id uint64, n *node) {
	records := len(n.kids) > 0
	if n.kind == mapping && records {
		kind := like(n.kids[0])
		records = n.kids[0].kind != scalar
		for _, kid := range n.kids {
			records = records && like(kid) == kind
		}
	}
	for i, kid := range n.kids {
		if records {
			f.record(s, hash(id, "entries"), "entry", kid, 0, n.kind == list)
		}
		if kid.kind == scalar {
			continue
		}
		if n.kind == mapping {
			f.tree(s, hash(id, "."+n.keys[i]), kid)
		} else {
			f.tree(s, hash(id, "[]"), kid)
		}
	}
}

var (
	pair    = regexp.MustCompile(`(?:^|[\s{,("'])([A-Za-z_$][\w$]*)["']?\s*[:=]\s*(\d+\b|"[^"]*"|'[^']*')`)
	counted = regexp.MustCompile(`^\s*["']?[\w$.]+["']?\s*[:=]\s*(\d+)\s*[,;]?\s*(?://.*|#.*)?$`)
	tuple   = regexp.MustCompile(`^\s*\(\s*([^\s,()]+)\s*,`)
	noteID  = regexp.MustCompile(`(?:\b[A-Z][A-Za-z]{0,7}[-_]|#|\^\pL*-?)\d+\b`)
	element = regexp.MustCompile(`^\s*<([\w:.-]+)[^<>]*>[^<]*</`)
)

// lines adds what lines of code, markup and notes say in the way of records.
func (f *fields) lines(s int, all []string) {
	j := f.job
	switch j.kind.family {
	case code:
		blocks := j.blocks(all)
		for i, line := range all {
			j.spend(2 * len(line))
			assignment := strings.ContainsAny(line, "=:")
			if !assignment && !strings.Contains(line, "(") {
				continue
			}
			j.spend(60 * len(line))
			if assignment {
				for _, m := range pair.FindAllStringSubmatch(line, 50) {
					f.add(s, hash(0, m[1]), m[1], m[2], false)
				}
				if m := counted.FindStringSubmatch(line); m != nil {
					f.add(s, hash(blocks[i], "="), "number", m[1], false)
				}
			}
			if m := tuple.FindStringSubmatch(line); m != nil {
				f.add(s, hash(blocks[i], "("), "first value", m[1], false)
			}
		}
	case markup:
		blocks := j.blocks(all)
		for i, line := range all {
			j.spend(10 * len(line))
			if m := element.FindStringSubmatch(line); m != nil {
				f.add(s, hash(blocks[i], "<"), "element", m[1], false)
			}
		}
	case prose:
		if f.notes == nil {
			f.notes = make(map[string]note, len(all))
		}
		for i, line := range all {
			j.spend(5 * len(line))
			if strings.ContainsAny(line, "-_#^") && strings.ContainsAny(line, "0123456789") {
				j.spend(30 * len(line))
				n, ok := f.notes[line]
				if !ok {
					if id := noteID.FindString(line); id != "" {
						n = note{hash(0, digits.ReplaceAllString(id, "")), "number " + id, id}
					}
					f.notes[line] = n
				}
				if n.id != "" {
					f.add(s, n.key, n.name, n.id, false)
				}
			}
			if i == 0 || !tableRow.MatchString(line) || !tableRow.MatchString(all[i-1]) || tableRule.MatchString(line) {
				continue
			}
			for c, text := range tableCells(line) {
				f.add(s, hash(j.under[s][i], strconv.Itoa(c)), "cell", text, true)
			}
		}
	}
}

// checkFields runs over all versions and the result.
func (j *job) checkFields(trees [4]*node) string {
	f := &fields{job: j, all: map[uint64]*field{}, seen: map[uint64]byte{}, ids: map[uint64]*[4]int{}}
	least := 0
	for s, all := range [4][]string{j.all[inBase], j.all[inOurs], j.all[inTheirs], j.texts} {
		switch j.kind.family {
		case data:
			f.tree(s, 0, trees[s])
		case records:
			for _, text := range all {
				j.spend(20 * len(text))
				if n, ok := parseJSON(text); ok {
					f.record(s, 0, "record", n, 0, true)
				}
			}
		case table:
			if j.comma == 0 {
				return ""
			}
			header := cells(all[0], j.comma)
			for _, row := range all[1:] {
				j.spend(5 * len(row))
				for c, text := range cells(row, j.comma) {
					f.add(s, uint64(c), header[min(c, len(header)-1)], strings.TrimSpace(text), true)
				}
			}
		default:
			if least = 1; j.kind.family == code {
				least = 2
			}
			f.lines(s, all)
		}
	}
	return f.check(least)
}
