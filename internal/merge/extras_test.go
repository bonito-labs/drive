package merge

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

func swap(s string, pairs ...string) string { return strings.NewReplacer(pairs...).Replace(s) }

// TestBothAdd is about what git refuses. Ours is what is saved already. Want ""
// means that it is refused here too.
func TestBothAdd(t *testing.T) {
	const doc = "# Log\n\n## Monday\n\nFirst note.\n"
	const rows = "| a | b |\n|---|---|\n| x | y |\n"
	for _, c := range []struct{ what, name, base, ours, theirs, want string }{
		{"bullets", "a.md", "# T\n\n- a\n", "- z\n", "- b\n", ""},
		{"bullets with details", "a.md", "# T\n\n- a\n  more\n", "- z\n  one\n", "- b\n  two\n", ""},
		{"rows", "a.md", rows, "| p | q |\n", "| r | s |\n", ""},
		{"sections", "a.md", doc, "\n## Wednesday\n\nMine.\n", "\n## Tuesday\n\nYours.\n", ""},
		{"sections by time", "a.md", doc, "\n## 2026-12-25 10:30\nMine.\n", "\n## 2026-12-25 11:30\nYours.\n", ""},
		{"lines with a time to the minute", "a.log", "2026-12-24 10:00 up\n", "2026-12-24 11:00 down\n", "2026-12-24 12:00 up\n", ""},
		{"records without a time", "a.jsonl", "{\"id\":1}\n", "{\"id\":9}\n", "{\"id\":3}\n", ""},
		{"rows of a table", "a.csv", "id,n\n1,a\n", "2,b\n", "3,c\n", ""},
		{"rows by id", "a.csv", "id,n\n1,a\n", "9,b\n", "3,c\n", ""},
		{"table rows by id", "a.md", "| id | name |\n|---|---|\n| 1 | pen |\n", "| 3 | mat |\n", "| 2 | lamp |\n", ""},
		{"bullets by id", "a.md", "- T-1: a\n", "- T-10: b\n", "- T-9: c\n", ""},

		{"later lines first", "a.log", "2026-12-24 10:00:00 up\n", "2026-12-24 12:00:00 down\n2026-12-24 14:00:00 up\n", "2026-12-24 11:00:00 ping\n2026-12-24 13:00:00 pong\n",
			"2026-12-24 11:00:00 ping\n2026-12-24 12:00:00 down\n2026-12-24 13:00:00 pong\n2026-12-24 14:00:00 up\n"},
		{"later records first", "a.jsonl", `{"id":"a","ts":"2026-12-24T10:00:00Z"}` + "\n", `{"id":"c","ts":"2026-12-24T12:00:00Z"}` + "\n", `{"id":"b","ts":"2026-12-24T11:00:00Z"}` + "\n",
			`{"id":"b","ts":"2026-12-24T11:00:00Z"}` + "\n" + `{"id":"c","ts":"2026-12-24T12:00:00Z"}` + "\n"},
		{"lines of one second", "a.log", "2026-12-24 10:00:00 up\n", "2026-12-24 11:00:00 worker connected\n", "2026-12-24 11:00:00 cache ready\n", "2026-12-24 11:00:00 cache ready\n2026-12-24 11:00:00 worker connected\n"},
		{"numbers on one side", "a.log", "2026-12-24 10:00:00 up\n", "2026-12-24 11:00:00 sent 3 mails\n", "2026-12-24 12:00:00 down\n", "2026-12-24 11:00:00 sent 3 mails\n2026-12-24 12:00:00 down\n"},
		{"rows by id and another column", "a.csv", "id,who,n\nr1,ann,5\nr2,bo,6\n", "r3,cy,7\n", "r4,di,\n", ""},

		{"numbers on both sides", "a.log", "2026-12-24 10:00:00 up\n", "2026-12-24 11:00:00 took 3, 7 left\n", "2026-12-24 12:00:00 took 1, 9 left\n", ""},
		{"one thing in both", "a.log", "2026-12-24 10:00:00 up\n", "2026-12-24 11:00:00 ann takes INC-41\n", "2026-12-24 12:00:00 bo takes INC-41\n", ""},
		{"a time only", "a.log", "10:00:00 up\n", "11:00:00 down\n", "12:00:00 up\n", ""},
		{"a line before the last one", "a.log", "2026-12-24 10:00:00 up\n", "2026-12-24 09:00:00 late\n", "2026-12-24 12:00:00 down\n", ""},
		{"more below a line", "a.log", "2026-12-24 10:00:00 up\n", "2026-12-24 11:00:00 down\n  why\n", "2026-12-24 12:00:00 ping\n", ""},
		{"a row that goes on from the one above", "a.csv", "id,who\n1,ann\n", "2,\n", "3,cy\n", ""},
		{"a list that is not in order", "a.md", "- 2026-12-24 a\n- 2026-12-20 b\n", "- 2026-12-30 c\n", "- 2026-12-10 d\n", ""},

		{"rows without an id", "a.csv", "who,n\nx,a\n", "y,b\n", "z,c\n", ""},
		{"balances", "a.csv", "id,balance\n1,1000\n", "2,900\n", "3,950\n", ""},
		{"balances in a table", "a.md", "| a | b |\n|---|---|\n| open | 1000 |\n", "| rent | 900 |\n", "| power | 950 |\n", ""},
		{"balances in a log", "a.log", "2026-12-24 open, bal 100\n", "2026-12-25 rent, bal 80 now\n", "2026-12-26 power, bal 90 now\n", ""},
		{"balances at the start of a log", "a.log", "2026-12-24 bal 100 open\n", "2026-12-25 bal 80 rent\n", "2026-12-26 bal 90 power\n", ""},
		{"balances in records", "a.jsonl", "{\"left\":9}\n", "{\"left\":8}\n", "{\"left\":7}\n", ""},
		{"a total and an entry", "a.md", "- one bolt\n", "- Total: 1\n", "- one nut\n", ""},
		{"a title in a table", "a.md", "| a | b |\n|---|---|\n| x | y |\n", "| **Cancelled** | |\n", "| p | q |\n", ""},
		{"a title in a list", "a.md", "- a\n", "- Later:\n", "- call bank\n", ""},
		{"a line that was saved before", "a.log", "2026-12-25 10:00:00 up\n", "2026-12-25 10:01:00 ann one\n2026-12-25 10:02:00 bo two\n2026-12-25 10:02:00 ann two\n", "2026-12-25 10:02:00 ann two\n2026-12-25 10:03:00 ann three\n", ""},
		{"a record that was saved before", "a.jsonl", "{\"at\":\"2026-12-25 10:00:00\"}\n", "{\"at\":\"2026-12-25 10:01:00\"}\n{\"at\":\"2026-12-25 10:02:00\"}\n", "{\"at\":\"2026-12-25 10:02:00\"}\n{\"at\":\"2026-12-25 10:03:00\"}\n", ""},
		{"a line with more below it", "a.log", "2026-12-25 10:00:00 up\n", "2026-12-25 10:01:00 fail\n  disk\n", "2026-12-25 10:01:00 fail\n  net\n", ""},
		{"the same words in one minute", "stock.log", "2026-12-25 09:00 in 9 crates\n", "2026-12-25 10:01 out 1 crate\n2026-12-25 10:05 ann home\n", "2026-12-25 10:01 out 1 crate\n2026-12-25 10:07 bo home\n", ""},
		{"the same record in one minute", "a.jsonl", "{\"at\":\"2026-12-25 09:00\"}\n", "{\"at\":\"2026-12-25 10:01\"}\n{\"at\":\"2026-12-25 10:02\"}\n", "{\"at\":\"2026-12-25 10:02\"}\n{\"at\":\"2026-12-25 10:03\"}\n", ""},
		{"times that cannot be compared", "a.log", "24.12.2026 10:00 up\n", "24.12.2026 11:00 down\n", "25.12.2026 11:00 up\n", ""},
		{"a day and none", "a.csv", "at,n\n2026-12-24,x\n2026-12-26,y\n", "soon,z\n", "2026-12-25,w\n", ""},
		{"times of two zones", "a.log", "2026-12-24T10:00:00Z up\n", "2026-12-24T11:00:00Z down\n", "2026-12-24T11:30:00+02:00 up\n", ""},
		{"sentences", "a.txt", "One.\n", "Two.\n", "Three.\n", ""},
		{"paragraphs", "a.md", doc, "\nMine.\n", "\nYours.\n", ""},
		{"lines of a log without a time", "a.log", "1\n", "9 b\n", "3 a\n", ""},
		{"two new files", "a.md", "", "- Mine\n", "- Yours\n", ""},
		{"code", "a.go", "package a\n", "\nfunc b() {}\n", "\nfunc c() {}\n", ""},
		{"settings", ".env", "A=1\n", "B=1\n", "C=1\n", ""},
		{"numbered steps", "a.md", "# T\n\n1. a\n", "2. b\n", "2. c\n", ""},
		{"numbered steps with a gap", "a.md", "# T\n\n1. a\n\n", "2. b\n", "2. c\n", ""},
		{"numbered sections", "a.md", "# T\n\n## 1. Goal\n\nx\n", "\n## 2. Plan\n\nx\n", "\n## 2. Budget\n\ny\n", ""},
		{"numbered names", "a.md", "# T\n\n## Step 1\n\nx\n", "\n## Step 2: Plan\n\nx\n", "\n## Step 2: Budget\n\ny\n", ""},
		{"numbered bullets", "a.md", "- ADR-1 a\n", "- ADR-2 b\n", "- ADR-2 c\n", ""},
		{"the same bullet", "a.md", "- a\n", "- buy milk\n", "- Buy milk\n", ""},
		{"the same bullet in other words", "a.md", "- a\n", "- buy some milk today\n", "- buy oat milk today\n", ""},
		{"one name", "a.md", "- A: 1\n", "- Owner: ann\n", "- Owner: bo\n", ""},
		{"the same section", "a.md", doc, "\n## Tuesday\n\nDid a.\n", "\n## Tuesday\n\nDid b.\n", ""},
		{"a section and a note", "a.md", doc, "\n## Mine\n\nText.\n", "\nMore on Monday.\n", ""},
		{"a section below and one beside", "a.md", doc, "\n### Mine\n\nText.\n", "\n## Tuesday\n\nText too.\n", ""},
		{"a bullet and details of the last", "a.md", "- a\n", "- b\n", "  more on a\n", ""},
		{"bullets of two levels", "a.md", "- a\n  - a1\n", "  - a2\n", "- b\n", ""},
		{"a row and text", "a.md", rows, "\nText.\n", "| 3 | 4 |\n", ""},
		{"rows of two widths", "a.md", rows, "| p | q | r |\n", "| r | s |\n", ""},
		{"an open code block", "a.md", doc, "\n## A\n\n```\ncode\n", "\n## B\n\nText.\n", ""},
		{"dated and not", "a.log", "2026-12-24 10:00 up\n", "2026-12-24 11:00 down\n", "  because of it\n", ""},
		{"the same record", "a.jsonl", "{\"id\":1}\n", "{\"id\":2,\"a\":1}\n", "{\"id\":2,\"a\":2}\n", ""},
		{"a broken record", "a.jsonl", "{\"id\":1}\n", "{\"id\":2\n", "{\"id\":3}\n", ""},
		{"the same id", "a.csv", "id,n\n1,a\n", "2,b\n", "2,c\n", ""},
		{"the same row", "a.csv", "who,n\nx,a\n", "y,b\n", "y,b\nz,c\n", ""},
	} {
		t.Run(c.what, func(t *testing.T) {
			if c.want != "" {
				c.want = c.base + c.want
			}
			got, _ := checkMerge(t, c.name, versions{c.base, c.base + c.ours, c.base + c.theirs})
			if got != c.want {
				t.Fatalf("got  %q\nwant %q", got, c.want)
			}
		})
	}
}

func TestLongLog(t *testing.T) {
	var log strings.Builder
	for at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC); log.Len() < 900<<10; at = at.Add(time.Minute) {
		log.WriteString(at.Format(time.DateTime) + " a worker handled a request\n")
	}
	base := log.String()
	const mine, other = "2027-01-01 10:00:00 ada is here\n", "2027-01-01 10:01:00 bo is here\n"
	if got, why := merge("app.log", []byte(base), []byte(base+mine), []byte(base+other)); string(got) != base+mine+other {
		t.Fatalf("not merged: %s", why)
	}
}

// What a neighbour of a new key or item means for it is not known.
func TestNewKeys(t *testing.T) {
	for _, c := range []struct{ what, name, base, ours, theirs string }{
		{"in JSON", "a.json", "{\n  \"a\": \"x\"\n}\n", "{\n  \"a\": \"x\",\n  \"b\": \"y\"\n}\n", "{\n  \"a\": \"x\",\n  \"c\": \"z\"\n}\n"},
		{"in YAML", "a.yaml", "s:\n  a: x\n", "s:\n  a: x\n  c: z\n", "s:\n  a: x\n  d: w\n"},
		{"in TOML", "a.toml", "[d]\na = \"1\"\n", "[d]\na = \"1\"\nc = \"1\"\n", "[d]\na = \"1\"\ne = \"1\"\n"},
		{"items of a list", "a.yaml", "s:\n  - x\n", "s:\n  - x\n  - z\n", "s:\n  - x\n  - w\n"},
	} {
		t.Run(c.what, func(t *testing.T) { both(t, c.name, c.base, c.ours, c.theirs, "") })
	}
}

// TestManyAdd lets several writers add entries at once, over and over, and looks
// for every entry in the end, whole and once.
func TestManyAdd(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 5))
	for name, format := range map[string][2]string{
		"a.log":   {"2026-12-25 00:00:00 start\n", "2026-12-25 %[3]s event %[2]s\n"},
		"a.jsonl": {"{\"id\":\"start\",\"at\":\"2026-12-25T00:00:00Z\"}\n", "{\"id\":\"e%[1]d\",\"at\":\"2026-12-25T%[3]sZ\"}\n"},
	} {
		t.Run(name, func(t *testing.T) {
			saved, n := format[0], 100
			var kept []string
			for range rounds(50) {
				base := saved
				for range 1 + r.IntN(4) {
					n++
					entry := fmt.Sprintf(format[1], n, strings.Repeat(string(rune('a'+n%26)), 1+n/26), fmt.Sprintf("%02d:%02d:00", n/60, n%60))
					got, ok := checkMerge(t, name, versions{base, saved, base + entry})
					if !ok {
						t.Fatalf("refused %q after\n%s\nbase\n%s\n%s", entry, saved, base, Why(name, []byte(base), []byte(saved), []byte(base+entry)))
					}
					saved, kept = got, append(kept, entry)
				}
			}
			for _, entry := range kept {
				if strings.Count(saved, strings.TrimSpace(entry)+"\n") != 1 {
					t.Fatalf("%q is not whole in\n%s", entry, saved)
				}
			}
		})
	}
}
