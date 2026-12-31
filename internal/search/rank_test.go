package search_test

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/search"
)

// docx returns a small document with these paragraphs.
func docx(t testing.TB, paragraphs ...string) string {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	f, err := z.Create("word/document.xml")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprint(f, `<w:document xmlns:w="w"><w:body>`)
	for _, p := range paragraphs {
		p = strings.NewReplacer("&", "&amp;", "<", "&lt;").Replace(p)
		fmt.Fprintf(f, "<w:p><w:r><w:t>%s</w:t></w:r></w:p>", p)
	}
	fmt.Fprint(f, `</w:body></w:document>`)
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func ranked(t testing.TB, x *search.Index, src search.Source, opt api.SearchOptions) api.SearchPage {
	t.Helper()
	page, err := x.Search(t.Context(), src, opt)
	if err != nil {
		t.Fatalf("%+v: %v", opt, err)
	}
	return page
}

// shown writes an answer as short text: the paths in order, then the lines.
func shown(page api.SearchPage) string {
	var b strings.Builder
	for _, h := range page.Hits {
		b.WriteString(h.Path)
		for _, l := range h.Lines {
			fmt.Fprintf(&b, " %d:%s", l.Line, l.Text)
			if l.Place != "" {
				fmt.Fprintf(&b, "@%s", l.Place)
			}
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func paths(page api.SearchPage) []string {
	out := []string{}
	for _, h := range page.Hits {
		out = append(out, h.Path)
	}
	return out
}

// drive makes a drive in memory holding pairs of path and content.
func drive(t testing.TB, pairs ...string) (api.Drive, search.Source) {
	t.Helper()
	d := apitest.NewMem("test").Open(ada)
	for i := 0; i < len(pairs); i += 2 {
		put(t, d, pairs[i], pairs[i+1])
	}
	return d, search.Over(d)
}

// sameAnswer compares an answer with the whole one. With phrases, one from an
// index may leave files uncounted, and must say so.
func sameAnswer(got, whole api.SearchPage) bool {
	if got.More && len(got.Hits) < whole.Total {
		if got.Total > whole.Total {
			return false
		}
		got.Total, got.More = whole.Total, false
	}
	return reflect.DeepEqual(got, whole)
}

// both runs a search without an index and with a warm one, which must agree.
func both(t *testing.T, src search.Source) func(query string) api.SearchPage {
	t.Helper()
	x := openSmall(t, t.TempDir(), search.Limits{})
	addAll(t, x, src)
	return func(query string) api.SearchPage {
		t.Helper()
		opt := api.SearchOptions{Query: query, Limit: api.MaxHits}
		plain := ranked(t, nil, src, opt)
		if indexed := ranked(t, x, src, opt); !sameAnswer(indexed, plain) {
			t.Fatalf("%q differs with an index:\n%+v\n%+v", query, indexed, plain)
		}
		return plain
	}
}

func TestWordsThatMatch(t *testing.T) {
	texts := map[string]string{
		"snake":  "set conn_timeout_ms here",
		"camel":  "func getUserName(id int)",
		"server": "the HTTPServer and its URLs",
		"kebab":  "a well-known-thing",
		"dotted": "call config.Load now, version 3.14.2",
		"accent": "Caf\u00e9 cre\u0300me, stra\u00dfe, \u00c5ngstr\u00f6m, don't",
		"cjk":    "\u6771\u4eac\u90fd\u306e\u5929\u6c17 and \u732b",
		"thai":   "\u0e20\u0e32\u0e29\u0e32\u0e44\u0e17\u0e22",
		"forms":  "merged the files; indexing queries, classes, matches, caches and stopped cookies",
		"plan":   "a plan to hope and note the bar",
		"plane":  "the plane",
		"wide":   "\uff26\uff55\uff4c\uff4c width and \ufb01le",
		"nfd":    "\u304b\u3099\u304f\u3053\u3046",
		"number": "error 404 on port 8080",
	}
	var pairs []string
	for name, text := range texts {
		pairs = append(pairs, name, text)
	}
	_, src := drive(t, pairs...)
	find := both(t, src)
	for query, want := range map[string]string{
		"conn_timeout_ms": "snake", "connTimeoutMs": "snake", "conn-timeout-ms": "snake", "conntimeoutms": "snake", "timeout": "snake",
		"getUserName": "camel", "getusername": "camel", "user name": "camel", "get_user_name": "camel", "users": "camel",
		"http server": "server", "httpserver": "server", "url": "server",
		"wellknownthing": "kebab", "known": "kebab",
		"config.load": "dotted", "configload": "dotted", "load": "dotted", "3.14.2": "dotted", "314": "",
		"cafe": "accent", "CREME": "accent", "strasse": "accent", "angstrom": "accent", "dont": "accent", "don't": "accent",
		"\u6771\u4eac": "cjk", "\u5929\u6c17": "cjk", "\u732b": "cjk", "\u90fd": "cjk", "\u4eac\u6771": "", "\u0e44\u0e17\u0e22": "thai",
		"merge": "forms", "merging": "forms", "file": "forms wide", "index": "forms", "query": "forms", "class": "forms",
		"match": "forms", "cache": "forms", "caching": "forms", "stop": "forms", "cookie": "forms",
		"planned": "plan", "plane": "plane", "hop": "", "not": "", "bare": "",
		"full": "wide", "\u304c\u304f": "nfd", "404": "number", "8080": "number", "40": "",
	} {
		got := paths(find(query))
		slices.Sort(got)
		if strings.Join(got, " ") != want {
			t.Errorf("%q: %v, want %q", query, got, want)
		}
	}
}

func TestPhrasesAndExclusion(t *testing.T) {
	_, src := drive(t,
		"a", "the connection\ntimeout was long",
		"b", "timeout of the connection",
		"c", "ConnectionTimeout = 5",
		"d", "connection only, draft",
		"e", "nothing to see",
	)
	find := both(t, src)
	for query, want := range map[string]string{
		`"connection timeout"`:             "c a",
		`connection timeout`:               "c b a d",
		`"connection timeout" -draft`:      "c a",
		`connection -draft`:                "c b a",
		`connection -"connection timeout"`: "b d",
		`connection -connectionTimeout`:    "b d",
		`timeout -long -5`:                 "b",
		`"connection`:                      "c d b a",
		`connection OR AND *( ) "" -`:      "a b c d",
		`"timeout" nothing`:                "a b c",
		`"connection timeout" draft`:       "a c",
		`"the" timeout`:                    "a b",
		`"timeout" "draft"`:                "",
	} {
		got := strings.Join(paths(find(query)), " ")
		if !sameSet(got, want) {
			t.Errorf("%q: %q, want %q", query, got, want)
		}
	}
	lines := find(`"connection timeout"`)
	for _, h := range lines.Hits {
		if h.Path == "a" && (len(h.Lines) != 2 || h.Lines[0].Line != 1 || h.Lines[1].Line != 2) {
			t.Errorf("a phrase over a line break shows both lines: %+v", h.Lines)
		}
	}
	for _, query := range []string{"", "  ", "-draft", `""`, "?!", "- -"} {
		if _, err := search.Grep(t.Context(), src, api.GrepOptions{Pattern: "x"}); err != nil {
			t.Fatal(err)
		}
		if _, err := (*search.Index)(nil).Search(t.Context(), src, api.SearchOptions{Query: query}); api.CodeOf(err) != api.CodeInvalid {
			t.Errorf("%q: %v", query, err)
		}
	}
}

func sameSet(a, b string) bool {
	x, y := strings.Fields(a), strings.Fields(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}

func TestOrder(t *testing.T) {
	filler := strings.Repeat("filler words go here ", 200)
	_, src := drive(t,
		"notes/budget.md", "numbers for next year",
		"notes/a.md", "the budget, once",
		"notes/b.md", "budget budget budget",
		"notes/long.md", "budget budget budget "+filler,
		"budget/c.md", "nothing about it",
		"other/all.md", "budget and review "+filler,
		"other/some.md", "budget budget budget budget budget",
		"z/tie.md", "tiebreak", "y/tie.md", "tiebreak",
	)
	find := both(t, src)
	got := paths(find("budget"))
	at := func(p string) int { return slices.Index(got, p) }
	if len(got) != 7 {
		t.Fatalf("budget: %v", got)
	}
	if at("notes/budget.md") > at("notes/a.md") {
		t.Errorf("a name counts more than one word in the text: %v", got)
	}
	if at("notes/b.md") > at("notes/long.md") {
		t.Errorf("a short file says more than a long one: %v", got)
	}
	if at("budget/c.md") < 0 {
		t.Errorf("a folder name counts: %v", got)
	}
	if got := paths(find("budget review")); got[0] != "other/all.md" {
		t.Errorf("all the words come first: %v", got)
	}
	// One that has all the words comes before one that says one of them more.
	_, src = drive(t, "full", "zebra yak "+filler, "part", "yak yak yak yak", "z1", "zebra", "z2", "zebra", "z3", "zebra")
	if got := paths(both(t, src)("zebra yak")); got[0] != "full" {
		t.Errorf("all the words come first: %v", got)
	}
	if got := paths(find("tiebreak")); !slices.Equal(got, []string{"y/tie.md", "z/tie.md"}) {
		t.Errorf("ties go by path: %v", got)
	}
}

func TestLines(t *testing.T) {
	var text strings.Builder
	text.WriteString("alpha\n")
	for range 20 {
		text.WriteString("alpha\n")
	}
	text.WriteString("beta gamma\nalpha\n" + strings.Repeat("\u00e9x ", 400) + "needle delta " + strings.Repeat("\u65e5", 400) + "\n")
	_, src := drive(t, "f", text.String())
	page := both(t, src)("alpha beta gamma needle delta")
	h := page.Hits[0]
	var numbers []int
	for _, l := range h.Lines {
		numbers = append(numbers, l.Line)
		if len(l.Text) > 300 || !utf8.ValidString(l.Text) {
			t.Errorf("line %d: %d bytes", l.Line, len(l.Text))
		}
		if l.Line == 24 && !strings.Contains(l.Text, "needle delta") {
			t.Errorf("a long line is cut around the words: %q", l.Text)
		}
	}
	if len(numbers) != api.MaxHitLines || !slices.IsSorted(numbers) || !slices.Contains(numbers, 22) || !slices.Contains(numbers, 24) {
		t.Errorf("lines %v", numbers)
	}
}

func TestLinesShowDifferentWords(t *testing.T) {
	_, src := drive(t, "f", strings.Repeat("alpha beta\n", 20)+"gamma\n")
	h := both(t, src)("alpha beta gamma").Hits[0]
	if len(h.Lines) != api.MaxHitLines || h.Lines[4].Line != 21 {
		t.Errorf("%+v", h.Lines)
	}
}

func TestTextInOtherEncodingsCountsAsUnread(t *testing.T) {
	_, src := drive(t,
		"latin1.txt", "migration caf\xe9\n",
		"utf16.txt", "\xff\xfem\x00i\x00",
		"program", "\x7fELF\x00\x01\xff",
		"photo.jpg", "\xff\xfe\xe9",
		"plan.txt", "migration",
	)
	if page := both(t, src)("migration"); page.Unread != 2 || page.Total != 1 {
		t.Errorf("unread %d, total %d: %v", page.Unread, page.Total, paths(page))
	}
}

func TestDocuments(t *testing.T) {
	_, src := drive(t,
		"plan.docx", docx(t, "Project Plan", "The migration starts in March."),
		"broken.docx", "PK\x03\x04 not really",
		"locked.docx", "\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1 secret",
		"scan.pdf", "%PDF-1.4\n%%EOF",
		"migration.png", "\x89PNG\x00\x01",
		"same.txt", docx(t, "migration"),
	)
	find := both(t, src)
	page := find("migration")
	if page.Unread != 3 || page.Total != 2 {
		t.Fatalf("unread %d, total %d: %v", page.Unread, page.Total, paths(page))
	}
	for _, h := range page.Hits {
		switch h.Path {
		case "plan.docx":
			if h.Format != "docx" || len(h.Lines) != 1 || h.Lines[0].Line != 2 {
				t.Errorf("plan: %+v", h)
			}
		case "migration.png":
			if h.Format != "" || len(h.Lines) != 0 {
				t.Errorf("an image is found by its name alone: %+v", h)
			}
		default:
			t.Errorf("found %s", h.Path)
		}
	}
	// A file that could not be read is still found by its name.
	if page := find("broken"); page.Total != 1 || page.Hits[0].Format != "" {
		t.Errorf("broken: %+v", page)
	}
}

// What a file is read as follows its name, so the same bytes may give two
// answers, which the index must keep apart.
func TestSameBytesUnderTwoNames(t *testing.T) {
	sheet := "%PDF-1.4\n1 0 obj << /Type /Page /Contents 2 0 R >> endobj\n2 0 obj << >>\nstream\nBT (inside) Tj ET\nendstream endobj\n"
	for _, names := range [][2]string{{"a.pdf", "b.txt"}, {"b.pdf", "a.txt"}} {
		_, src := drive(t, names[0], sheet, names[1], sheet)
		find := both(t, src)
		if page := find("endstream"); page.Total != 1 || !strings.HasSuffix(page.Hits[0].Path, ".txt") {
			t.Errorf("%v: %v", names, paths(page))
		}
		if page := find("inside"); page.Total != 2 {
			t.Errorf("%v: %v", names, paths(page))
		}
	}
}

func TestFolderAndGlob(t *testing.T) {
	_, src := drive(t, "a/x.md", "word", "a/y.go", "word", "ab/z.md", "word", "b/a/w.md", "word")
	for want, opt := range map[string]api.SearchOptions{
		"a/x.md a/y.go":           {Folder: "a"},
		"a/x.md ab/z.md b/a/w.md": {Glob: "*.md"},
		"b/a/w.md":                {Folder: "b", Glob: "**/*.md"},
	} {
		opt.Query = "word"
		page := ranked(t, nil, src, opt)
		if got := strings.Join(paths(page), " "); got != want || page.Total != len(page.Hits) {
			t.Errorf("%+v: %q of %d, want %q", opt, got, page.Total, want)
		}
	}
	if _, err := (*search.Index)(nil).Search(t.Context(), src, api.SearchOptions{Query: "word", Folder: "none"}); api.CodeOf(err) != api.CodeNotFound {
		t.Error(err)
	}
}

// Words that say little do not put a file behind one that has them.
func TestFillerWords(t *testing.T) {
	_, src := drive(t, "start.md", "warm warm warm index", "other.md", "how does the index of it go, warm or not, "+strings.Repeat("and so on ", 100))
	find := both(t, src)
	if got := paths(find("how does the index warm")); !slices.Equal(got, []string{"start.md", "other.md"}) {
		t.Errorf("%v", got)
	}
	if got := paths(find("how does")); !slices.Equal(got, []string{"other.md"}) {
		t.Errorf("filler words alone are searched for: %v", got)
	}
}

// The text of a document is taken out once and kept until the document goes.
func TestDocumentTextIsKept(t *testing.T) {
	dir := t.TempDir()
	x := openSmall(t, dir, search.Limits{Docs: 1, Segments: 1, Idle: 100, WarmFiles: 1000, WarmBytes: 1 << 30})
	_, src := drive(t, "a.docx", docx(t, "kept words"))
	addAll(t, x, src)
	x.Wait()
	kept := func() []string {
		names, _ := filepath.Glob(filepath.Join(dir, "text-*"))
		return names
	}
	if len(kept()) != 1 {
		t.Fatalf("kept %v", kept())
	}
	counting := &readCounter{Source: src}
	if page := ranked(t, x, counting, api.SearchOptions{Query: "kept"}); len(page.Hits[0].Lines) != 1 || counting.reads != 0 {
		t.Fatalf("%+v after %d reads", page, counting.reads)
	}
	// A damaged copy is made again from the document.
	good, _ := os.ReadFile(kept()[0])
	for at := range good {
		bad := slices.Clone(good)
		bad[at] ^= 0x40
		write(t, kept()[0], bad)
		if page := ranked(t, x, src, api.SearchOptions{Query: "kept"}); len(page.Hits[0].Lines) != 1 || page.Hits[0].Lines[0].Text != "kept words" {
			t.Fatalf("byte %d: %+v", at, page)
		}
	}
	x.Elapse(100 * 3600e9)
	_, more := drive(t, "b.txt", "other text")
	addAll(t, x, more)
	x.Wait()
	if len(kept()) != 0 {
		t.Errorf("the text of a dropped document stays: %v", kept())
	}
	write(t, filepath.Join(dir, "text-00112233445566778899aabbccddeeff.gz"), []byte("orphan"))
	x.Close()
	openSmall(t, dir, search.Limits{}).Wait()
	if len(kept()) != 0 {
		t.Errorf("after opening: %v", kept())
	}
}

type readCounter struct {
	search.Source
	reads int
}

func (c *readCounter) Read(ctx context.Context, f search.File, buf []byte) ([]byte, error) {
	c.reads++
	return c.Source.Read(ctx, f, buf)
}

// A caller who may see one folder learns nothing of the rest, however much of
// it the index holds: not a hit, a count, or how rare a word is.
func TestNarrowedSourceLearnsNothing(t *testing.T) {
	m := apitest.NewMem("test")
	all := m.Open(ada)
	alone := apitest.NewMem("test").Open(ada)
	open := []string{"open/a", "alpha beta", "open/b", "beta beta gamma", "open/c.docx", docx(t, "alpha gamma")}
	for i := 0; i < len(open); i += 2 {
		put(t, all, open[i], open[i+1])
		put(t, alone, open[i], open[i+1])
	}
	x := openSmall(t, t.TempDir(), search.Limits{})
	for i := range 40 {
		put(t, all, fmt.Sprintf("secret/%d", i), "alpha alpha secretword "+strings.Repeat("long ", i))
	}
	put(t, all, "secret/broken.pdf", "%PDF no")
	addAll(t, x, search.Over(all))
	narrow := search.Over(m.Open(apitest.Grant{Actor: ada.Actor, Prefix: "open"}))
	for _, query := range []string{"alpha", "alpha beta gamma", "secretword", "secretword alpha", `"alpha beta"`, "long"} {
		opt := api.SearchOptions{Query: query}
		want, got := ranked(t, nil, search.Over(alone), opt), ranked(t, x, narrow, opt)
		for i := range want.Hits {
			want.Hits[i].ID, want.Hits[i].Rev = "", 0
		}
		for i := range got.Hits {
			got.Hits[i].ID, got.Hits[i].Rev = "", 0
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%q:\n got %+v\nwant %+v", query, got, want)
		}
	}
}

var vocabulary = []string{
	"alpha", "beta", "gamma", "delta", "Alpha", "BETA", "connection", "connections", "timeout", "timeouts", "merge", "merging", "merged",
	"conn_timeout", "connTimeout", "conn-timeout", "conn.timeout", "getUserName", "user", "name", "HTTPServer", "caf\u00e9", "cafe",
	"\u6771\u4eac", "\u6771\u4eac\u90fd", "\u732b", "\u0e44\u0e17\u0e22", "42", "3.14", "don't", "plan", "plane", "x", "_", "-", ".", "\"",
}

func someWords(r *rand.Rand, n int) string {
	var b strings.Builder
	for range r.IntN(n + 1) {
		b.WriteString(vocabulary[r.IntN(len(vocabulary))])
		b.WriteString([]string{" ", " ", " ", "\n", ", ", "", "\r\n", "  "}[r.IntN(8)])
		if r.IntN(60) == 0 {
			b.WriteString(strings.Repeat("y ", 200))
		}
	}
	return b.String()
}

func someQuery(r *rand.Rand) string {
	var b strings.Builder
	for range 1 + r.IntN(4) {
		word := func() string { return vocabulary[r.IntN(len(vocabulary))] }
		switch r.IntN(9) {
		case 0:
			fmt.Fprintf(&b, `"%s %s" `, word(), word())
		case 1:
			fmt.Fprintf(&b, `-%s `, word())
		case 2:
			fmt.Fprintf(&b, `-"%s %s" `, word(), word())
		case 3:
			fmt.Fprintf(&b, "%s_%s ", word(), word())
		case 4:
			fmt.Fprintf(&b, "d%d f%d ", r.IntN(4), r.IntN(10))
		default:
			b.WriteString(word() + " ")
		}
	}
	return b.String()
}

func someContent(t testing.TB, r *rand.Rand) (ext, content string) {
	switch r.IntN(14) {
	case 0:
		return "docx", docx(t, someWords(r, 8), someWords(r, 8))
	case 1:
		return "docx", "damaged " + someWords(r, 4)
	case 2:
		// The same bytes under a name that is not a document's.
		return "md", docx(t, "alpha beta")
	case 3:
		return "bin", "\x00" + someWords(r, 8)
	case 4:
		return "pdf", "%PDF-1.4\n1 0 obj << /Type /Page /Contents 2 0 R >> endobj\n2 0 obj << >>\nstream\nBT (" +
			[]string{"alpha beta", "gamma connection timeout", "merged plan"}[r.IntN(3)] + ") Tj ET\nendstream endobj\n"
	}
	return []string{"md", "go", "txt"}[r.IntN(3)], someWords(r, 40)
}

// farSource has several of its files read at once.
type farSource struct{ search.Source }

func (farSource) ReadsAhead() int { return 8 }

func (s farSource) ReadLater(ctx context.Context, f search.File, buf []byte) ([]byte, error) {
	return s.Read(ctx, f, buf)
}

// The answer without an index, with a cold one, a warm one, one that knows
// some files, and one that was damaged, is the same.
func TestSearchIsTheSameWithAndWithoutIndex(t *testing.T) {
	compared, hits, lines, phrases := 0, 0, 0, 0
	for seed := range uint64(either(3, 20)) {
		r := rand.New(rand.NewPCG(seed, 99))
		d := apitest.NewMem("test").Open(ada)
		near := search.Over(d)
		src := near
		if seed%2 == 1 {
			src = farSource{near}
		}
		dir := t.TempDir()
		limits := search.Limits{Docs: 1 + r.IntN(8), Text: 200 + r.IntN(2000), Segments: 1 + r.IntN(4), WarmFiles: 1 + r.IntN(30), WarmBytes: 1 << 30}
		x := openSmall(t, dir, limits)
		for round := range 14 {
			for range 4 {
				ext, content := someContent(t, r)
				put(t, d, fmt.Sprintf("d%d/f%d.%s", r.IntN(4), r.IntN(10), ext), content)
			}
			switch r.IntN(6) {
			case 0, 1:
				addAll(t, x, src) // warm
			case 2:
				// Half warm: only some of the files.
				x.Add(t.Context(), src, src.Files(t.Context(), fmt.Sprintf("d%d", r.IntN(4)), ""))
			case 3:
				x.Close()
				damage(t, r, dir)
				x = openSmall(t, dir, limits)
			case 4:
				x.Close()
				x = openSmall(t, t.TempDir(), limits) // cold
				dir = t.TempDir()
				x.Close()
				x = openSmall(t, dir, limits)
			}
			for range 25 {
				opt := api.SearchOptions{
					Query: someQuery(r), Limit: []int{0, 1, 3, 100}[r.IntN(4)],
					Folder: []string{"", "", "d1", "d2"}[r.IntN(4)], Glob: []string{"", "", "*.md", "d1/**", "*.docx"}[r.IntN(5)],
				}
				want, err := (*search.Index)(nil).Search(t.Context(), near, opt)
				got, err2 := x.Search(t.Context(), src, opt)
				if api.CodeOf(err) != api.CodeOf(err2) {
					t.Fatalf("%+v: %v and %v", opt, err, err2)
				}
				if !sameAnswer(got, want) {
					t.Fatalf("seed %d round %d %+v:\n got %+v\nwant %+v", seed, round, opt, got, want)
				}
				compared++
				hits += len(want.Hits)
				for _, h := range want.Hits {
					lines += len(h.Lines)
				}
				if strings.Contains(opt.Query, `"`) && want.Total > 0 {
					phrases++
				}
				x.Wait()
			}
		}
	}
	if hits < compared || lines < compared || phrases < compared/20 {
		t.Fatalf("too little was tried: %d searches, %d hits, %d lines, %d with phrases", compared, hits, lines, phrases)
	}
}

// No query or text breaks the search, and lines stay whole and short.
func FuzzSearch(f *testing.F) {
	f.Add(`"connection timeout" conn_timeout -draft`, "the connection\ntimeout of conn_timeout")
	f.Add(`-"a b" "c d e`, "東京都 ไทย café getURLs2 3.14")
	f.Add(`x`, strings.Repeat("x日 ", 200))
	f.Fuzz(func(t *testing.T, query, text string) {
		src := newFiles(text)
		page, err := (*search.Index)(nil).Search(t.Context(), src, api.SearchOptions{Query: query})
		if err != nil {
			if api.CodeOf(err) != api.CodeInvalid {
				t.Fatal(err)
			}
			return
		}
		for _, h := range page.Hits {
			last := 0
			for _, l := range h.Lines {
				if l.Line <= last || len(l.Text) > 300 || !utf8.ValidString(l.Text) || !strings.Contains(text, l.Text) {
					t.Fatalf("%+v", h.Lines)
				}
				last = l.Line
			}
		}
	})
}

// A phrase of common words is looked for only in the files that could be shown.
func TestCommonPhraseReadsFewFiles(t *testing.T) {
	var texts []string
	for i := range 2000 {
		text := strings.Repeat("err if ", 1+i%3) + strings.Repeat("pad ", i%40)
		if i%2 == 0 {
			text = strings.Repeat("if err ", 1+i%5) + text
		}
		texts = append(texts, text)
	}
	src := newFiles(texts...)
	x := openSmall(t, t.TempDir(), search.Limits{})
	addAll(t, x, src)
	opt := api.SearchOptions{Query: `"if err"`, Limit: 5}
	whole := ranked(t, nil, src, opt)
	counting := &countingSource{Source: src}
	got := ranked(t, x, counting, opt)
	if !sameAnswer(got, whole) || !got.More || !got.Complete || !whole.Complete {
		t.Errorf("got %d of %d more %v: %v\nwant %d: %v", len(got.Hits), got.Total, got.More, paths(got), whole.Total, paths(whole))
	}
	if n := counting.reads.Load(); n > 100 {
		t.Errorf("read %d files", n)
	}
}

type countingSource struct {
	search.Source
	reads atomic.Int64
}

func (c *countingSource) Read(ctx context.Context, f search.File, buf []byte) ([]byte, error) {
	c.reads.Add(1)
	return c.Source.Read(ctx, f, buf)
}
