package merge

import (
	"regexp"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// The place a deleted unit had on the side that keeps it is a number on one side only.
var places = []struct {
	pattern *regexp.Regexp
	to      string
}{
	{regexp.MustCompile(`\b(line|row)s \d+ to \d+`), "$1 N"},
	{regexp.MustCompile(`the (line|row) (after (line|row) \d+|at the start)`), "$1 N"},
	{regexp.MustCompile(`row \d+ \(([^)]*)\)`), "the row with $1"},
	{regexp.MustCompile(`\d+`), "N"},
}

func sentence(why string) string {
	for _, p := range places {
		why = p.pattern.ReplaceAllString(why, p.to)
	}
	return why
}

// checkWhy checks what holds for every answer of Why, and returns it.
func checkWhy(t testing.TB, name string, v versions) string {
	t.Helper()
	base, ours, theirs := []byte(v[inBase]), []byte(v[inOurs]), []byte(v[inTheirs])
	why, swapped := Why(name, base, ours, theirs), Why(name, base, theirs, ours)
	_, merged := Merge(name, base, ours, theirs)
	for _, said := range []string{why, swapped} {
		unsafe := strings.ContainsFunc(said, func(r rune) bool { return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) })
		if merged != (said == "") || utf8.RuneCountInString(said) > 160 || unsafe || said != "" && !strings.HasSuffix(said, ".") {
			t.Fatalf("%s: merged %v, but says %q\n%q", name, merged, said, v)
		}
	}
	return why
}

func TestWhy(t *testing.T) {
	long := strings.Repeat("k", 60)
	for _, c := range []struct{ title, name, base, ours, theirs, want, swapped string }{
		{"merges", "a.txt", "a\nb\nc\n", "x\nb\nc\n", "a\nb\nz\n", "", ""},
		{"kind", "a.lock", "a", "b", "c", "Files of this kind are not merged.", ""},
		{"large", "a.txt", "a", "b", strings.Repeat("x", MaxSize+1), "The file is too large to be merged.", ""},
		{"binary", "a.txt", "a", "b\x00", "c", "The file is not text, so it is not merged.", ""},
		{"ends", "a.txt", "a\nb\n", "a\r\nb\n", "a\nc\n", mayDepend, ""},
		{"line", "a.txt", "a\nb\nc\n", "a\nx\nc\n", "a\ny\nc\n", "Both changed line 2.", ""},
		{"lines", "a.txt", "a\nb\nc\nd\n", "a\nx\ny\nd\n", "a\nu\nv\nd\n", "Both changed lines 2 to 3.", ""},
		{"insert", "a.txt", "a\nb\n", "a\nx\nb\n", "a\ny\nb\n", "Both added something after line 1.", ""},
		{"delete", "a.txt", "a\nb\nc\n", "a\nc\n", "a\ny\nc\n", "One side deleted the line after line 1, the other changed it.",
			"One side deleted line 2, the other changed it."},
		{"moved", "a.txt", "one two\nb\nc\nd\n", "b\nc\nd\none two\n", "one two three\nb\nc\nd\n", "One side deleted the line at the start, the other changed it.",
			"One side deleted line 1, the other changed it."},
		{"neighbors", "a.txt", "a\nb\nc\nd\n", "a\nx\nc\nd\n", "a\nb\ny\nd\n", mayDepend, ""},
		{"code name", "a.go", "package a\n", "package a\n\nfunc F() {}\n", "package a\n\nfunc F() int { return 1 }\n", "Both added something after line 1.", ""},
		{"setting", "a.ini", "a=1\nb=2\n", "port=1\na=1\nb=2\n", "a=1\nb=2\nport=2\n", `Both added "port".`, ""},
		{"field", "a.go", "type T struct {\n\tA int\n\tB int\n}\n", "type T struct {\n\tA int\n\tC int\n\tB int\n}\n",
			"type T struct {\n\tA int\n\tB int\n\tC string\n}\n", `Both added "C".`, ""},
		{"table row", "a.md", "| who | job |\n|---|---|\n| ann | mail |\n", "| who | job |\n|---|---|\n| ann | web |\n",
			"| who | job |\n|---|---|\n| ann | db |\n", "Both changed line 3.", ""},
		{"heading", "a.md", "# Plan\n\none\ntwo\nthree\n", "# Plan\n\nuno\ntwo\nthree\n", "# Plan\n\none\ndos\nthree\n",
			mayDepend, ""},
		{"renamed heading", "a.md", "## Keep\n\n- a\n- b\n", "## Drop\n\n- a\n- b\n", "## Keep\n\n- a\n- b\n- c\n",
			"One side renamed, moved or removed a title and the other changed what is under it.", ""},
		{"front matter", "a.md", "---\nstatus: a\n---\nx\n", "---\nstatus: b\n---\nx\n", "---\nstatus: c\n---\nx\n", "Both changed line 2.", ""},
		{"body after front matter", "a.md", "---\na: 1\n---\nx\n", "---\na: 1\n---\ny\n", "---\na: 1\n---\nz\n", "Both changed line 4.", ""},
		{"csv cell", "a.csv", "id,price\n1,a\n7,b\n", "id,price\n1,a\n7,c\n", "id,price\n1,a\n7,d\n", "Both changed price in row 3 (id 7).", ""},
		{"csv deleted", "a.csv", "id,n\n1,a\n7,b\n", "id,n\n1,a\n", "id,n\n1,a\n7,c\n", "One side deleted the row with id 7 and the other changed it.",
			"One side deleted row 3 (id 7) and the other changed it."},
		{"csv same id", "a.csv", "id,n\n1,a\n", "id,n\n1,a\n2,b\n", "id,n\n1,a\n2,c\n", "Both added id 2.", ""},
		{"csv columns", "a.csv", "id,n\n1,a\n", "id,m\n1,a\n", "id,o\n1,a\n", "Both changed row 1.", ""},
		{"tsv column", "a.tsv", "id\tn\tp\n1\ta\t\n", "id\tn\n1\ta\n", "id\tn\tp\n1\ta\t5\n", "Both changed rows 1 to 2.", ""},
		{"csv without key", "a.csv", "a\nx\nx\n", "a\ny\nx\n", "a\nz\nx\n", "Both changed rows 2 to 3.", ""},
		{"json path", "a.json", `{"server":{"port":1}}`, `{"server":{"port":2}}`, `{"server":{"port":3}}`, "Both changed server.port.", ""},
		{"json by id", "a.json", `{"t":[{"id":4,"a":1}]}`, `{"t":[{"id":4,"a":2}]}`, `{"t":[{"id":4,"a":3}]}`, "Both changed t[1].a.", ""},
		{"json by name", "a.json", `{"t":[{"name":"x","a":1}]}`, `{"t":[{"name":"x","a":2}]}`, `{"t":[{"name":"x","a":3}]}`, "Both changed t[1].a.", ""},
		{"json by place", "a.json", `{"t":[1,2]}`, `{"t":[1,3]}`, `{"t":[1,4]}`, "Both changed t[2].", ""},
		{"yaml deleted", "a.yaml", "jobs:\n  test:\n    a: 1\n  b: 2\n", "jobs:\n  b: 2\n", "jobs:\n  test:\n    a: 3\n  b: 2\n",
			"One side deleted jobs.test and the other changed it.", ""},
		{"yaml documents", "a.yaml", "a: 1\n", "a: 2\n---\nb: 1\n", "a: 3\n", "Both changed document 1.a.", ""},
		{"toml", "a.toml", "[server]\nport = 1\n", "[server]\nport = 2\n", "[server]\nport = 3\n", "Both changed server.port.", ""},
		{"notebook", "a.ipynb", `{"cells":[{"id":"sum","source":"a"}]}`, `{"cells":[{"id":"sum","source":"b"}]}`, `{"cells":[{"id":"sum","source":"c"}]}`,
			"Both changed cells[1].source.", ""},
		{"jsonl", "a.jsonl", "{\"id\":7,\"a\":1}\n", "{\"id\":7,\"a\":2}\n", "{\"id\":7,\"a\":3}\n", "Both changed line 1.", ""},
		{"jsonl without id", "a.jsonl", "{\"a\":1}\n", "{\"a\":2}\n", "{\"a\":3}\n", "Both changed line 1.", ""},
		{"unreadable", "a.json", `{}`, `{`, `{"a":1}`, "One of the versions cannot be read as JSON.", ""},
		{"unsafe key", "a.json", `{"a\n‮b` + long + `":1}`, `{"a\n‮b` + long + `":2}`, `{"a\n‮b` + long + `":3}`,
			"Both changed ab" + long + ".", ""},
	} {
		t.Run(c.title, func(t *testing.T) {
			v := versions{c.base, c.ours, c.theirs}
			if got := checkWhy(t, c.name, v); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
			if c.swapped == "" {
				c.swapped = c.want
			}
			if got := checkWhy(t, c.name, versions{c.base, c.theirs, c.ours}); got != c.swapped {
				t.Errorf("swapped: got %q, want %q", got, c.swapped)
			}
		})
	}
}

func TestWhyCorpus(t *testing.T) {
	specific, generic := 0, 0
	for _, s := range corpus(t) {
		why := checkWhy(t, s.name, s.versions)
		if (why != "") != (s.refuse && !s.known) {
			t.Errorf("%s: says %q", s.file, why)
		}
		v := s.versions
		if swapped := Why(s.name, []byte(v[inBase]), []byte(v[inTheirs]), []byte(v[inOurs])); sentence(swapped) != sentence(why) {
			t.Errorf("%s: %q, but swapped %q", s.file, why, swapped)
		}
		switch {
		case why == mayDepend:
			generic++
		case why != "":
			specific++
			t.Logf("%s: %s", s.file, why)
		}
	}
	t.Logf("%d refused cases get a specific reason, %d the generic sentence", specific, generic)
	if specific*10 < (specific+generic)*7 {
		t.Errorf("fewer than 70%% are specific")
	}
}

func FuzzWhy(f *testing.F) {
	names := []string{"a.txt", "a.md", "a.csv", "a.json", "a.jsonl", "a.yaml", "a.toml", "a.ipynb", "a.xml", "a.log", "a.tsv", "a.go", "a.ini", "a.lock"}
	for i, text := range []string{"a\nb\nc\n", "---\nk: 1\n---\n# T\n\n| a | b |\n|---|---|\n| 1 | 2 |\n", "id,a\n1,2\n2,\"x\ny\"\n",
		`{"a": [1, {"id": 2}, {"id": 3}]}`, "{\"id\":1}\n{\"id\":2}\n", "a: 1 # c\nb:\n  - x\n  - name: y\n---\nc: 2\n",
		"a = 1\n[[b]]\nid = 2\n", `{"cells":[{"id":"x","source":[]}],"nbformat":4}`, "<a>\n<b id=\"1\"/>\n</a>\n", "1 a\n2 b\n", "a\tb\n1\t2\n",
		"func f() {\n\tx := 1\n}\n", "[s]\na=1\n", "a"} {
		f.Add(uint8(i), text, text+"x", "x"+text)
		f.Add(uint8(i), text, strings.Replace(text, "1", "3", 1), strings.Replace(text, "1", "4", 1))
		f.Add(uint8(i), text, strings.Replace(text, "a", "", 1), strings.Replace(text, "a", "z", 1))
	}
	f.Fuzz(func(t *testing.T, kind uint8, base, ours, theirs string) {
		checkWhy(t, names[int(kind)%len(names)], versions{base, ours, theirs})
	})
}
