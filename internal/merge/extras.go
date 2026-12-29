package merge

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"time"
)

// appended joins what two writers added at the end of one log or file of JSON
// lines, the only thing that is merged though git refuses. Neither may have
// changed anything else, and every new line has a full date and a time to the
// second in the form of the line before. They come in the order of time.
//
// Lines that may count on from others or point at them are refused.
func (j *job) appended() bool {
	base, n := j.all[inBase], len(j.all[inBase])
	if f := j.kind.family; f != prose && f != records || n == 0 || j.open != [3]bool{} {
		return false
	}
	for _, all := range j.all[inOurs:] {
		if len(all) <= n || !slices.Equal(all[:n], base) {
			return false
		}
	}
	var events [3][]event
	var previous [3]string // what each writer saw before their next entry
	var numbers [3]bool
	known := map[string]side{}
	ids := map[string]bool{}
	for i, text := range base {
		if i < n-20 && j.kind.family == prose {
			continue
		}
		e, dated := j.event(text)
		if dated {
			events[inBase] = append(events[inBase], e)
		}
		numbers[inBase] = numbers[inBase] || i >= n-20 && e.counts()
		ids[strings.ToLower(e.id)] = true
	}
	for s := inOurs; s <= inTheirs; s++ {
		last, ok := j.event(base[n-1])
		previous[s] = last.said
		for _, text := range j.all[s][n:] {
			e, dated := j.event(text)
			if !ok || !dated || e.form != last.form || e.time < last.time || pointing.MatchString(e.said) {
				return false
			}
			last = e
			events[s] = append(events[s], e)
			numbers[s] = numbers[s] || e.counts()
			// With mixed line endings cut leaves CR on CRLF lines. Compare
			// the events without it, keeping the original bytes for output.
			key := text
			if j.onLF {
				key = strings.TrimSuffix(key, "\r")
			}
			names := []string{"\n" + key}
			for name := range words(e.said) {
				if digit.MatchString(name) || ids[name] {
					names = append(names, name)
				}
			}
			for _, name := range names {
				if known[name] == inOurs+inTheirs-s {
					return false
				}
				known[name] = s
			}
		}
	}
	for _, e := range slices.Concat(events[inOurs], events[inTheirs]) {
		id := strings.ToLower(e.id)
		if id != "" && ids[id] {
			return false
		}
		ids[id] = true
	}
	if numbers[inOurs] && numbers[inTheirs] || numbers[inBase] && (numbers[inOurs] || numbers[inTheirs]) {
		return false // a total, perhaps
	}
	if j.kind.family == prose && j.rivals(events) {
		return false
	}
	for i, text := range base {
		j.out = append(j.out, line{text, [3]int{i, i, i}})
	}
	mine, other := events[inOurs], events[inTheirs]
	var seen [3]int // how many entries from the opposite side preceded our last one
	for o, t := 0, 0; o < len(mine) || t < len(other); {
		// In one second the text decides, so that nothing depends on who saved first.
		s, i, added := inTheirs, t, mine[:o]
		if t == len(other) || o < len(mine) && cmp.Or(strings.Compare(mine[o].time, other[t].time), strings.Compare(j.all[inOurs][n+o], j.all[inTheirs][n+t])) < 0 {
			s, i, added = inOurs, o, other[:t]
			o++
		} else {
			t++
		}
		// A word like "it" may mean the line before, so nothing may come in between.
		if len(added) > seen[s] {
			next := events[s][i].said
			if i > 0 && leaning.MatchString(next) || j.kind.family == prose && interrupts(previous[s], next, added[seen[s]:]) {
				j.out = nil
				return false
			}
		}
		previous[s] = events[s][i].said
		seen[s] = len(added)
		j.add(s, n+i, n+i+1)
	}
	return true
}

// A repeated label with a different value can change who a reply is
// about. A reply that names the original value, or another entry with the
// same label, can still be put in time order.
func interrupts(before, after string, added []event) bool {
	a := logWords(before)
	n := len(a) - 1
	if n < 2 {
		return false
	}
	parallel := func(b []string) bool {
		return len(b) == len(a) && slices.Equal(a[:n], b[:n]) && a[n] != b[n]
	}
	if b := logWords(after); slices.Contains(b, a[n]) || parallel(b) {
		return false
	}
	for _, e := range added {
		if parallel(logWords(e.said)) {
			return true
		}
	}
	return false
}

// logWords are the words of an entry in order.
func logWords(text string) []string {
	all := token.FindAllString(same(text), -1)
	for i, word := range all {
		all[i] = strings.TrimRight(word, ".,:/_+-")
	}
	return all
}

// event is a line of a log or a record. Times of one form can be compared.
type event struct{ time, form, id, said string }

var (
	stamp = regexp.MustCompile(`^(\[?)(\d{4}[-/]\d\d[-/]\d\d[T ]\d\d:\d\d:\d\d(?:[.,]\d+)?)( ?(?:Z|UTC|GMT|[+-]\d\d(?::?\d\d)?))?(?:[\s\],:;|]|$)`)
	// What follows a time and may belong to it: "p.m.", "MSK", "Europe/Kyiv".
	zone       = regexp.MustCompile(`^\W*(?:([\p{Lu}]{2,5})(?:[^\pL]|$)|\pL+/\pL|(?i:[ap]\.? ?m)(?:[^\pL]|$)|上午|下午|午前|午後)`)
	severities = []string{"TRACE", "DEBUG", "DBG", "INFO", "INF", "WARN", "WRN", "ERROR", "ERR", "FATAL", "OK", "PASS", "FAIL"}
	digit      = regexp.MustCompile(`\d`)
	digitRuns  = regexp.MustCompile(`\d+`)
	fullDate   = regexp.MustCompile(`\d{4}[-/]\d\d[-/]\d\d`)
	// A number, also in "USD90", "x9" and "two left", but not in a name such as INC-41.
	bareNumber = regexp.MustCompile(`(?:^|[^\pL\pN_-])[-_]*\pN|[\pL_]\pN|(?i:\b(?:two|three|four|five|six|seven|eight|nine|ten|eleven|twelve)\b)`)
	pointing   = regexp.MustCompile(`(?i)(?:^|[^\pL])(?:ditto|dito|idem|same|above|previous|last)(?:[^\pL]|$)|''|(?:^|\s)["〃″](?:\s|$)|同上|上記|上述|以上`)
	leaning    = regexp.MustCompile(`(?i)(?:^|[^\pL])(?:it|that|this|them|again|also|too|before|dto|undo|undid)(?:[^\pL]|$)|^\W*(?:\pL?\W*$|\.\.\.|…|\^)`)
)

func (e event) counts() bool { return bareNumber.MatchString(fullDate.ReplaceAllString(e.said, "")) }

// event reads one line. It is false if the time is missing or not certain.
func (j *job) event(text string) (e event, ok bool) {
	j.spend(100 * len(text))
	when := text
	if e.said = text; j.kind.family == records {
		when = e.record(text)
	}
	m := stamp.FindStringSubmatch(when)
	if m == nil {
		return e, false
	}
	rest := when[len(m[0]):]
	if j.kind.family == prose {
		e.said = rest
	}
	e.time = m[2]
	e.form += m[1] + digitRuns.ReplaceAllString(m[2], "0") + m[3]
	_, err := time.Parse(time.DateTime, strings.NewReplacer("/", "-", "T", " ").Replace(m[2][:19]))
	z := zone.FindStringSubmatch(rest)
	return e, err == nil && (z == nil || slices.Contains(severities, z[1]))
}

// record finds the time of a record, the key that it is under, its id and what
// else it says.
func (e *event) record(text string) (when string) {
	n, ok := parseJSON(text)
	if !ok {
		return ""
	}
	e.said = ""
	for i, name := range n.keys {
		value := plain(n.kids[i].value)
		switch {
		case when == "" && value != "" && stamp.FindString(value) == value:
			when, e.form = value, name
		case e.id == "" && explicitID(plain(name)) && value != "" && value != "null":
			e.id = value
		default:
			e.said += " " + n.kids[i].text()
		}
	}
	return when
}
