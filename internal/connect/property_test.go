package connect

import (
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

type gen struct {
	*rand.Rand
	nl, unit string
}

func newGen(seed uint64) gen {
	r := rand.New(rand.NewPCG(seed, 1))
	return gen{r, []string{"\n", "\r\n"}[r.IntN(2)], []string{"  ", "\t", "    ", ""}[r.IntN(4)]}
}

func (g gen) pick(s ...string) string { return s[g.IntN(len(s))] }

func (g gen) gap(comments bool, indent string) string {
	s := ""
	if g.unit != "" {
		s = g.pick(g.nl+indent, g.nl+indent, " ", "", g.nl+g.nl+indent)
	}
	if comments && g.IntN(6) == 0 {
		s += g.pick("/* c, } */", "// c {\""+g.nl+indent, "/* two"+g.nl+"lines */ ")
	}
	return s
}

func (g gen) jsonValue(depth int, comments bool, indent string) string {
	n := 8
	if depth > 3 {
		n = 6
	}
	switch g.IntN(n) {
	case 0:
		return "123456789012345678901234567890"
	case 1:
		return g.pick("-0.5e+3", "true", "false", "null", "0")
	case 6:
		return g.jsonObject(depth+1, comments, indent+g.unit, nil)
	case 7:
		var items []string
		for range g.IntN(3) {
			items = append(items, g.gap(comments, indent)+g.jsonValue(depth+1, comments, indent))
		}
		return "[" + strings.Join(items, ",") + "]"
	}
	return g.pick(`""`, `"a"`, `"é ☃"`, `"}{,:\"\\"`, `"// no"`, `"/* no */"`, `"\u0041"`)
}

// jsonObject writes a random object; path, if given, is made to exist.
func (g gen) jsonObject(depth int, comments bool, indent string, path []string) string {
	var members []string
	for i := range g.IntN(4) {
		members = append(members, `"k`+strconv.Itoa(i)+`"`+g.pick(":", ": ", " : ")+g.jsonValue(depth, comments, indent+g.unit))
	}
	if len(path) > 0 && g.IntN(3) > 0 {
		m := `"` + path[0] + `": ` + g.jsonObject(depth+1, comments, indent+g.unit, path[1:])
		at := g.IntN(len(members) + 1)
		members = append(members[:at], append([]string{m}, members[at:]...)...)
	}
	out := "{"
	for i, m := range members {
		if i > 0 {
			out += ","
		}
		out += g.gap(comments, indent+g.unit) + m
	}
	if comments && len(members) > 0 && g.IntN(4) == 0 {
		out += ","
	}
	return out + g.gap(comments, indent) + "}"
}

func (g gen) tomlValue(depth int) string {
	switch g.IntN(9) {
	case 0:
		return g.pick("1", "-9_000", "0xFF", "3.14e-2", "true", "inf", "1979-05-27", "1979-05-27T07:32:00.5-07:00", "07:32:00")
	case 1:
		return "99999999999999999"
	case 2:
		return `"""` + g.nl + `a "b" \` + g.nl + `  c"""`
	case 3:
		return `'''` + g.nl + `[mcp_servers.bonito]` + g.nl + `'''`
	case 4:
		if depth < 3 {
			return "[" + g.nl + g.unit + g.tomlValue(depth+1) + ", # c ]" + g.nl + "]"
		}
	case 5:
		if depth < 3 {
			return "{ a = " + g.tomlValue(depth+1) + `, "b.c" = 2 }`
		}
	}
	return g.pick(`""`, `"é \u00e9 \t"`, `'C:\no'`, `"# no"`)
}

func (g gen) toml() string {
	var b strings.Builder
	line := func(s string) {
		b.WriteString(s + g.pick("", "", " # c [x]") + g.nl)
		if g.IntN(4) == 0 {
			b.WriteString(g.pick("", "# comment") + g.nl)
		}
	}
	keys := func() {
		for i := range g.IntN(3) {
			n := strconv.Itoa(i)
			line(g.pick("k"+n, `"k `+n+`"`, "d.k"+n) + " = " + g.tomlValue(0))
		}
	}
	keys()
	if g.IntN(4) == 0 {
		line(`mcp_servers.dotted.command = "d"`)
	}
	for i := range g.IntN(4) {
		n := strconv.Itoa(i)
		line(g.pick("[t"+n+"]", "[[arr]]", `[ "q t".s`+n+` ]`, "[mcp_servers.s"+n+"]", "[mcp_servers.s"+n+".env]", "[projects.'/a b/"+n+"']"))
		keys()
	}
	out := b.String()
	if g.IntN(4) == 0 {
		out = strings.TrimRight(out, "\r\n")
	}
	if g.IntN(8) == 0 {
		out = "\ufeff" + out
	}
	return out
}

func (g gen) document(c Client) string {
	if c.format == formatTOML {
		return g.toml()
	}
	comments := c.format == formatJSONC
	out := g.jsonObject(0, comments, "", map[string][]string{
		"cursor": {"mcpServers"}, "claude": {"mcpServers"}, "opencode": {"mcp", "servers"},
	}[c.ID])
	if comments && g.IntN(5) == 0 {
		out = "// head" + g.nl + out
	}
	if g.IntN(8) == 0 {
		out = "\ufeff" + out
	}
	if g.IntN(2) == 0 {
		out += g.nl
	}
	return out
}

// check connects to a file holding in, and then takes it out both ways.
func check(t *testing.T, c Client, in string) {
	old, err := c.parse([]byte(in))
	if err != nil {
		return
	}
	if _, ok := old.entry("bonito"); ok {
		return
	}
	edits, parents, err := old.set("bonito", mustEntry(t, c), c.owned)
	if err != nil {
		t.Fatalf("%q: %v", in, err)
	}
	after := applyEdits([]byte(in), edits)
	if err := c.verify(old, after, "bonito"); err != nil {
		t.Fatalf("%q became %q: %v", in, after, err)
	}
	parses(t, c, after)
	doc, _ := c.parse(after)
	got, ok := doc.entry("bonito")
	if !ok || !same(got, mustEntry(t, c), c.owned) {
		t.Fatalf("%q became %q: entry %v", in, after, got)
	}
	if back, ok := newOrigin([]byte(in), after).undo(after); !ok || string(back) != in {
		t.Fatalf("%q undid to %q", in, back)
	}
	for _, known := range []int{parents, -1} {
		removed := applyEdits(after, doc.remove("bonito", known))
		parses(t, c, removed)
		back, err := c.parse(removed)
		if err != nil {
			t.Fatalf("%q removed to %q: %v", in, removed, err)
		}
		if d, ok := doc.(*jsonDoc); ok {
			back.(*jsonDoc).keys = d.keys
		}
		if _, ok := back.entry("bonito"); ok || !reflect.DeepEqual(old.others("bonito"), back.others("bonito")) {
			t.Fatalf("%q removed (%d) to %q", in, known, removed)
		}
	}
}

// Entries under several names, taken out in any order, give the first file back:
// no file, an empty one or the same bytes. With another setting added by hand on
// the way, only that setting is new.
func TestRandomNames(t *testing.T) {
	for _, id := range []string{"claude", "cursor", "opencode", "codex"} {
		c := client(t, id)
		for seed := range uint64(80) {
			g := newGen(seed)
			m := machine(t)
			path := c.files(m)[0]
			first, exists := "", true
			switch seed % 8 {
			case 0:
				exists = false
			case 1:
			case 2:
				first = g.pick("\n", "  \n\n", "\r\n")
			case 3:
				if c.format != formatTOML {
					first = g.pick("{}", "{}\n", "{ }", "{\n}\n")
				}
			default:
				first = g.document(c)
			}
			if exists {
				put(t, path, first)
			}
			names := []string{"bonito", "bonito-two", "bonito-three"}[:2+g.IntN(2)]
			// A setting written in by hand, at a random point.
			edited, when := false, -1
			if seed%8 < 2 && seed%3 == 0 {
				when = g.IntN(2 * len(names))
			}
			byHand := func() {
				data, _ := os.ReadFile(path)
				line := "theme = 1\n"
				if c.format != formatTOML {
					doc, err := parseJSON(data, false)
					if err != nil {
						t.Fatal(err)
					}
					switch {
					case doc.root == nil:
						data = []byte("{\"theme\": 1}\n")
					default:
						sep := ""
						if len(doc.root.members) > 0 {
							sep = ","
						}
						at := doc.root.start + 1
						data = []byte(string(data[:at]) + "\"theme\": 1" + sep + string(data[at:]))
					}
				} else {
					data = append([]byte(line), data...)
				}
				put(t, path, string(data))
				edited = true
			}
			step := 0
			next := func() {
				if step == when {
					byHand()
				}
				step++
			}
			for _, name := range names {
				next()
				s := server(c)
				s.Name = name
				connect(t, c, m, s, false)
			}
			// Connecting one again changes nothing about where it all started.
			if g.IntN(2) == 0 {
				s := server(c)
				s.Name = names[g.IntN(len(names))]
				if s.Command == "" {
					s.URL += "?again"
				} else {
					s.Args = append(s.Args, "--again")
				}
				connect(t, c, m, s, false)
			}
			// An edit that leaves nothing else in the file is still nothing.
			if seed%8 < 4 && seed%3 == 1 {
				if data, err := os.ReadFile(path); err == nil {
					put(t, path, string(data)+"\n")
				}
			}
			order := g.Perm(len(names))
			for _, i := range order {
				next()
				p, err := c.Disconnect(m, names[i])
				apply(t, p, err)
			}
			data, err := os.ReadFile(path)
			if edited {
				doc, perr := c.parse(data)
				if err != nil || perr != nil || !strings.Contains(string(data), "theme") || strings.Contains(string(data), "bonito") || strings.Contains(string(data), "mcp") {
					t.Fatalf("%s seed %d (%q, order %v): %q %v %v %v", id, seed, first, order, data, err, perr, doc)
				}
				continue
			}
			if exists != (err == nil) || string(data) != first {
				t.Fatalf("%s seed %d order %v: was %q (there %v), is %q (%v)", id, seed, order, first, exists, data, err)
			}
			if left, _ := filepath.Glob(filepath.Join(bonitoHome(m), "connect", "*")); len(left) != 0 {
				t.Fatalf("%s seed %d: left %v", id, seed, left)
			}
		}
	}
}

func mustEntry(t *testing.T, c Client) []field {
	t.Helper()
	want, _, err := c.entry(server(c))
	if err != nil {
		t.Fatal(err)
	}
	return want
}

func TestRandomDocuments(t *testing.T) {
	for _, id := range []string{"claude", "cursor", "opencode", "codex"} {
		c := client(t, id)
		parsed := 0
		for seed := range uint64(1500) {
			in := newGen(seed).document(c)
			if _, err := c.parse([]byte(in)); err != nil {
				t.Fatalf("seed %d: the generator wrote a bad file: %v\n%q", seed, err, in)
			}
			parsed++
			check(t, c, in)
			if t.Failed() {
				t.Fatalf("seed %d %q", seed, in)
			}
		}
		if parsed == 0 {
			t.Fatal("nothing checked")
		}
	}
}

func FuzzJSONC(f *testing.F) {
	for seed := range uint64(30) {
		f.Add(newGen(seed).document(clients[3]))
	}
	f.Add(`{"mcpServers":{"a":1,}}`)
	f.Add("{/**/}")
	f.Fuzz(func(t *testing.T, in string) {
		for _, c := range clients {
			if c.ID == "cursor" || c.ID == "opencode" {
				check(t, c, in)
			}
		}
	})
}

func FuzzTOML(f *testing.F) {
	for seed := range uint64(30) {
		f.Add(newGen(seed).toml())
	}
	f.Add("[mcp_servers]\n")
	f.Fuzz(func(t *testing.T, in string) { check(t, clients[2], in) })
}

// Python's TOML reader agrees that only our entry changed.
func TestTOMLWithPython(t *testing.T) {
	if testing.Short() {
		t.Skip("starts python3")
	}
	python, err := exec.LookPath("python3")
	if err != nil || exec.Command(python, "-I", "-c", "import tomllib").Run() != nil {
		t.Skip("no python3 with tomllib")
	}
	c := client(t, "codex")
	dir := t.TempDir()
	const script = `
import sys, glob, tomllib
def load(p):
    return tomllib.loads(open(p, "rb").read().decode("utf-8-sig"))
for before in glob.glob(sys.argv[1] + "/*.before"):
    a, b = load(before), load(before[:-6] + "after")
    entry = b["mcp_servers"].pop("bonito")
    if not b["mcp_servers"] and "mcp_servers" not in a:
        del b["mcp_servers"]
    if entry["url"] != "https://drive.example/mcp" or repr(a) != repr(b):
        sys.exit("differs: " + before)
`
	n := 0
	for seed := range uint64(600) {
		in := newGen(seed).toml()
		doc, err := c.parse([]byte(in))
		if err != nil {
			t.Fatal(err)
		}
		// tomllib is TOML 1.0 and wants no byte order mark, which it gets above.
		edits, _, err := doc.set("bonito", mustEntry(t, c), c.owned)
		if err != nil {
			t.Fatal(err)
		}
		base := dir + "/" + strconv.FormatUint(seed, 10)
		put(t, base+".before", in)
		put(t, base+".after", string(applyEdits([]byte(in), edits)))
		n++
	}
	out, err := exec.Command(python, "-I", "-c", script, dir).CombinedOutput()
	if err != nil {
		failed := strings.TrimSpace(string(out))
		if _, path, ok := strings.Cut(failed, "differs: "); ok {
			data, _ := os.ReadFile(path)
			failed += "\n" + strconv.Quote(string(data))
		}
		t.Fatal(failed)
	}
	t.Logf("%d files checked", n)
}
