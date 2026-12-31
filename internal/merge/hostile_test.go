package merge

import (
	"fmt"
	"math"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Small files that once took gigabytes or minutes. They take a tenth of a second
// here, and one or two on a shared CI machine.
func hostile() map[string]versions {
	title := func(n int) string { return "## " + strings.Repeat("x", n<<10) + "\n" + strings.Repeat("a\n", 20000) }
	many := func(n int, format string) string {
		var all strings.Builder
		for i := range n {
			fmt.Fprintf(&all, format, i)
		}
		return all.String()
	}
	cells := strings.Repeat(",", 300000-1)
	header := strings.TrimSuffix(many(300000, "c%did,"), ",")
	members := `{"id":1` + many(300000, `,"k%d":1`)
	comment := strings.Repeat("/**/", 1<<20-10)
	nested := "z = " + strings.Repeat("{a=", 5000) + "1" + strings.Repeat("}", 5000) + "\n"
	header100 := "[" + strings.Repeat("h", 100000) + "]\n" + many(8000, "k%d=1\n")
	inline := "z = {" + strings.Repeat("h", 50000) + " = {" + strings.TrimSuffix(many(8000, "k%d=1,"), ",") + "}}\n"
	wide := "id,a,b,c,d,e,f,g,h,i\n" + many(125000, "%d,,,,,,,,,\n")
	commas := strings.Repeat(",\t", 1<<20-10)
	return map[string]versions{
		"title.md":     {"one\n\n" + title(40) + "end\n", "ONE\n\n" + title(40) + "end\n", "one\n\n" + title(40) + "END\n"},
		"smaller.md":   {"one\n\n" + title(10) + "end\n", "ONE\n\n" + title(10) + "end\n", "one\n\n" + title(10) + "END\n"},
		"retitled.md":  {many(2800, "## a%d\n") + "x\ny\nz\n", many(2800, "## b%d\n") + "x\ny\nz\n", many(2800, "## a%d\n") + "x\ny\nq\n"},
		"columns.csv":  {header + "\n" + cells + "\n" + cells + "\n", header + "\nx" + cells + "\n" + cells + "\n", header + "\n" + cells + "\ny" + cells + "\n"},
		"members.json": {members + "}", members + `,"a":1}`, members + `,"b":1}`},
		"tables.toml":  {many(60000, "[[a%d]]\n"), "a=1\n" + many(60000, "[[a%d]]\n"), many(60000, "[[a%d]]\n") + "b=1\n"},
		"dots.toml":    {"a=1\n" + strings.Repeat("a.", 60000) + "b=1\n", "a=2\n" + strings.Repeat("a.", 60000) + "b=1\n", "a=1\n" + strings.Repeat("a.", 60000) + "b=1\nc=1\n"},
		"braces.toml":  {"a=1\nb=2\n" + strings.Repeat("a={", 20000), "a=2\nb=2\n" + strings.Repeat("a={", 20000), "a=1\nb=2\nc=1\n" + strings.Repeat("a={", 20000)},
		"nested.toml":  {nested, "x=1\n" + nested, nested + "y=1\n"},
		"header.toml":  {header100, "x=1\n" + header100, header100 + "y=1\n"},
		"inline.toml":  {inline, "x=1\n" + inline, inline + "y=1\n"},
		"wide.csv":     {wide, strings.Replace(wide, "0,", "x,", 1), wide + "x,,,,,,,,,\n"},
		"commas.csv":   {commas, "a" + commas, commas + "b"},
		"comments.c":   {comment + "\nb\nc\n", comment + "\nx\nc\n", comment + "\nb\ny\n"},
	}
}

// work returns how long a merge takes and how many bytes it allocates.
func work(name string, v versions) (time.Duration, uint64) {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	_, why := merge(name, []byte(v[inBase]), []byte(v[inOurs]), []byte(v[inTheirs]))
	took := time.Since(start)
	if why == broken {
		panic(fmt.Sprintf("%s: %.300q", name, v))
	}
	runtime.ReadMemStats(&after)
	return took, after.TotalAlloc - before.TotalAlloc
}

func checkWork(t testing.TB, name string, v versions, limit time.Duration) {
	t.Helper()
	most := uint64(400 << 20)
	if raceDetector {
		limit, most = 10*limit, math.MaxUint64
	}
	took, bytes := work(name, v)
	if took > limit { // the machine may have been busy
		again, _ := work(name, v)
		took = min(took, again)
	}
	t.Logf("%s: %v, %d MB allocated", name, took, bytes>>20)
	if took > limit || bytes > most {
		t.Errorf("%s: %v, %d MB allocated for %d, %d and %d bytes", name, took, bytes>>20, len(v[inBase]), len(v[inOurs]), len(v[inTheirs]))
	}
}

func TestHostile(t *testing.T) {
	for name, v := range hostile() {
		t.Run(name, func(t *testing.T) { checkWork(t, name, v, 5*time.Second) })
	}
}

// long repeats short pieces to versions of about size bytes.
func long(name, a, b, c string, size int, how uint8) versions {
	size = min(size, kindOf(name).most-3*len(a)-3*len(b)-2*len(c))
	fill := func(piece string) string {
		var all strings.Builder
		for i := 0; piece != "" && all.Len() < size/2; i++ {
			all.WriteString(strings.ReplaceAll(piece, "#", strconv.Itoa(i)))
		}
		return all.String()
	}
	x, y := fill(a), fill(b)
	switch how % 6 {
	case 0:
		return versions{x + y, c + x + y, x + y + c}
	case 1:
		return versions{x + y, x + c + y, y + x}
	case 2:
		return versions{x, x + y, x + c + y}
	case 3:
		return versions{c + x + c + y, x + c + y, c + x + y}
	case 4:
		return versions{x + c + y, y, x}
	}
	return versions{x + c + y, strings.ReplaceAll(x, "a", "b") + c + y, x + c + strings.ReplaceAll(y, "a", "b")}
}

// FuzzSlow looks for short pieces that take long when they are repeated.
func FuzzSlow(f *testing.F) {
	names := []string{"a.md", "a.txt", "a.go", "a.csv", "a.json", "a.jsonl", "a.yaml", "a.toml", "a.xml", "a.html", "a.ini", "go.mod", "a.tex", "a.org"}
	for i, piece := range []string{"## a#\n", "- a # b\n", "\tx# := a\n", "#,a\n", "[#,", "{\"id\":#}\n", "- a: #\n", "[a#]\n", "<a b=\"#\"/>\n", "<!--", "a#=1\n", "a/# v1.#\n",
		"\\section{a}\n", "* a\n", "a\n", "\n", "    ", "| a | # |\n", "```\n", "a:\n", "/*", "\"", "a ", "#.", "{\"a\":", " a", "'''", "a,", "[[a]]\n", "&a [*a,", "---\n", "a(", "\\"} {
		f.Add(uint8(i), uint8(i), piece, "a\n", "b\n")
		f.Add(uint8(i+3), uint8(i+1), piece, piece, "a\n")
	}
	f.Fuzz(func(t *testing.T, kind, how uint8, a, b, c string) {
		if len(a) > 200 || len(b) > 200 || len(c) > 200 {
			t.Skip()
		}
		name := names[int(kind)%len(names)]
		for _, size := range []int{60 << 10, 600 << 10, MaxSize} {
			checkWork(t, name, long(name, a, b, c, size, how), 5*time.Second) // it is far slower while fuzzing
		}
	})
}

// Real files that once were too large: a long history of changes and a program
// that both sides changed in hundreds of places.
func TestLarge(t *testing.T) {
	var notes, program strings.Builder
	for i := range 60000 {
		fmt.Fprintf(&notes, "- Fixed the reading of part %d, see issue #%d.\n", i, i)
	}
	for i := range 18000 {
		fmt.Fprintf(&program, "    call%d(first, second);\n", i)
	}
	for _, c := range []struct {
		name, text string
		every      int
	}{{"changes.md", notes.String(), 20000}, {"program.ts", program.String(), 20}} {
		lines := strings.SplitAfter(c.text, "\n")
		ours, theirs, want := slices.Clone(lines), slices.Clone(lines), slices.Clone(lines)
		for i := 5; i+c.every/2 < len(lines); i += c.every {
			ours[i], want[i] = "ours\n", "ours\n"
			theirs[i+c.every/2], want[i+c.every/2] = "theirs\n", "theirs\n"
		}
		v := versions{c.text, strings.Join(ours, ""), strings.Join(theirs, "")}
		got, why := merge(c.name, []byte(v[inBase]), []byte(v[inOurs]), []byte(v[inTheirs]))
		if string(got) != strings.Join(want, "") {
			t.Errorf("%s: %s", c.name, why)
		}
		checkWork(t, c.name, v, 5*time.Second) // shared CI machines take up to two
	}
}
