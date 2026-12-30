package merge

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"go.yaml.in/yaml/v3"
)

// A case is testdata/FORMAT/NAME.txt, where NAME is the file that is merged.
// It holds the sections base, ours and theirs, and then expected, or refuse
// with the reason. Lines before the first section are a comment, which starts
// with "Extra: " if git would refuse what is merged, or with "Known: " if a
// person has to choose, but the lines are still merged as git merges them.
// "Known: Extra: " is one that is merged though git refuses it.
type sample struct {
	name     string
	versions versions
	expected string
	refuse   bool
	file     string
	extra    bool // merged though git refuses, as the comment says
	known    bool // merged as git does, though it should be refused
}

func parseSample(name, text string) (sample, error) {
	s := sample{name: name, extra: strings.HasPrefix(strings.TrimPrefix(text, "Known: "), "Extra: "), known: strings.HasPrefix(text, "Known: ")}
	parts := map[string]*strings.Builder{}
	var part *strings.Builder
	for line := range strings.SplitAfterSeq(text, "\n") {
		if title, ok := strings.CutPrefix(line, "-- "); ok {
			// Git may check out section markers with CRLF. Keep the contents verbatim.
			title = strings.ReplaceAll(title, "\r\n", "\n")
			if title, ok = strings.CutSuffix(title, " --\n"); ok {
				if parts[title] != nil {
					return s, fmt.Errorf("two sections %q", title)
				}
				part = &strings.Builder{}
				parts[title] = part
				continue
			}
		}
		if part != nil {
			part.WriteString(line)
		}
	}
	for i, title := range []string{"base", "ours", "theirs"} {
		if parts[title] == nil {
			return s, fmt.Errorf("no section %q", title)
		}
		s.versions[i] = parts[title].String()
	}
	expected, refuse := parts["expected"], parts["refuse"]
	if (expected == nil) == (refuse == nil) || len(parts) != 4 || s.known && refuse == nil {
		return s, errors.New("needs base, ours, theirs, and either expected or refuse")
	}
	if s.refuse = refuse != nil; !s.refuse {
		s.expected = expected.String()
	}
	return s, nil
}

func TestSampleLineEndings(t *testing.T) {
	const text = "-- base --\r\na\r\n" +
		"-- ours --\nb\n" +
		"-- theirs --\r\n-- note\r\n" +
		"-- expected --\r\nx\r\ny"
	s, err := parseSample("a.txt", text)
	if err != nil {
		t.Fatal(err)
	}
	want := versions{"a\r\n", "b\n", "-- note\r\n"}
	if s.versions != want || s.expected != "x\r\ny" {
		t.Fatalf("got versions %q, expected section %q", s.versions, s.expected)
	}
}

// corpus reads all cases of testdata.
func corpus(t testing.TB) (all []sample) {
	t.Helper()
	err := filepath.WalkDir("testdata", func(file string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(file, ".txt") {
			return err
		}
		text, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		s, err := parseSample(strings.TrimSuffix(filepath.Base(file), ".txt"), string(text))
		s.file = strings.TrimSuffix(strings.TrimPrefix(filepath.ToSlash(file), "testdata/"), ".txt")
		all = append(all, s)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return all
}

func TestCorpus(t *testing.T) {
	dir := t.TempDir()
	merged, refused, known := 0, 0, 0
	for _, s := range corpus(t) {
		t.Run(s.file, func(t *testing.T) {
			got, ok := checkMerge(t, s.name, s.versions)
			if s.known {
				known++
				if want, clean := gitMerge(t, dir, s.versions); !ok {
					t.Fatal("refused now, so take the mark away")
				} else if clean == s.extra || clean && got != want {
					t.Fatalf("got\n%s\ngit\n%s", got, want)
				}
				return
			}
			if !ok {
				refused++
				if !s.refuse {
					t.Fatal("refused")
				}
				return
			}
			merged++
			if s.refuse {
				t.Fatalf("merged, but a person has to choose:\n%s", got)
			}
			if got != s.expected {
				t.Fatalf("got\n%s\nwant\n%s", got, s.expected)
			}
			if _, ok := gitMerge(t, dir, s.versions); ok == s.extra {
				t.Fatalf("git merges: %v, but the case says extra: %v", ok, s.extra)
			}
		})
	}
	t.Logf("%d merged, %d refused, %d wrong as in git", merged, refused, known)
}

// checkMerge checks what holds for every merge, whatever is in the files.
func checkMerge(t testing.TB, name string, v versions) (string, bool) {
	t.Helper()
	fail := func(what string, args ...any) {
		t.Helper()
		t.Fatalf("%s: %s\nbase\n%s\nours\n%s\ntheirs\n%s", name, fmt.Sprintf(what, args...), v[inBase], v[inOurs], v[inTheirs])
	}
	base, ours, theirs := []byte(v[inBase]), []byte(v[inOurs]), []byte(v[inTheirs])
	got, ok := Merge(name, base, ours, theirs)
	other, otherOK := Merge(name, base, theirs, ours)
	if ok != otherOK || !bytes.Equal(got, other) {
		fail("the sides count: %v %q, %v %q", ok, got, otherOK, other)
	}
	if Why(name, base, ours, theirs) == broken {
		fail("it panics")
	}
	if !ok {
		return "", false
	}
	said := func(data []byte) (lines []string) {
		for _, line := range written(data) {
			if len(words(line)) > 0 {
				lines = append(lines, strings.TrimSpace(line))
			}
		}
		return lines
	}
	for _, side := range [][]byte{ours, theirs} {
		// Someone who still has one side and gets the result sees no other change.
		if again, ok := Merge(name, side, got, side); !ok || !bytes.Equal(again, got) {
			fail("taking the result over one side gave %q", again)
		}
		if again, ok := Merge(name, base, got, side); ok && !slices.Equal(said(again), said(got)) {
			if want, clean := gitMerge(t, t.TempDir(), versions{v[inBase], string(got), string(side)}); !clean || want != string(again) {
				fail("merging again gave %q, not %q", again, got)
			}
		}
	}
	if parses(name, base) && parses(name, ours) && parses(name, theirs) && !parses(name, got) {
		fail("the result does not parse:\n%s", got)
	}
	return string(got), true
}

// written returns the lines that are not blank.
func written(data []byte) []string {
	data = bytes.TrimPrefix(data, []byte(byteOrderMark))
	return slices.DeleteFunc(strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n"), blank)
}

func parses(name string, data []byte) bool {
	data = bytes.TrimPrefix(data, []byte(byteOrderMark))
	switch path.Ext(name) {
	case ".json", ".ipynb":
		return json.Valid(data)
	case ".jsonl":
		for line := range bytes.SplitSeq(data, []byte("\n")) {
			if line = bytes.TrimSpace(line); len(line) > 0 && !json.Valid(line) {
				return false
			}
		}
	case ".toml":
		_, err := toml.Decode(string(data), &map[string]any{})
		return err == nil
	case ".yaml", ".yml":
		var any yaml.Node
		return yaml.Unmarshal(data, &any) == nil
	}
	return true
}

// shake edits a text at random: lines go, change, move, come twice or are new.
func shake(r *rand.Rand, text string) string {
	lines := strings.SplitAfter(text, "\n")
	for range 1 + r.IntN(3) {
		i, k := r.IntN(len(lines)), r.IntN(len(lines))
		switch r.IntN(7) {
		case 0:
			lines = slices.Delete(slices.Clone(lines), i, min(len(lines), i+1+r.IntN(3)))
		case 1:
			lines = slices.Insert(slices.Clone(lines), i, lines[k])
		case 2:
			lines[i], lines[k] = lines[k], lines[i]
		case 3:
			lines = slices.Insert(slices.Clone(lines), i, strings.Replace(lines[k], "a", "q", 1))
		case 4:
			if last := lines[len(lines)-1]; last == "" && len(lines) > 1 {
				number := strconv.Itoa(r.IntN(9000))
				lines[len(lines)-1] = digits.ReplaceAllString(strings.ReplaceAll(lines[len(lines)-2], "e", string(rune(97+r.IntN(26)))), number)
				lines = append(lines, "")
			}
		default:
			from, to := []string{"a", "e", "1", " ", "2"}[r.IntN(5)], []string{"u", "yy", "7", " x ", "3"}[r.IntN(5)]
			lines[i] = strings.Replace(lines[i], from, to, 1)
		}
		if len(lines) == 0 {
			return ""
		}
	}
	return strings.Join(lines, "")
}

// TestAgainstGit edits the files of the corpus at random and compares with git
// merge-file. What both merge has to come out the same, and what git refuses is
// merged only if both sides added to the end of a log.
func TestAgainstGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not here")
	}
	runs := 300
	if testing.Short() {
		runs = 60
	}
	if more, err := strconv.Atoi(os.Getenv("BONITO_TEST_GIT")); err == nil {
		runs = more
	}
	dir := t.TempDir()
	r := rand.New(rand.NewPCG(8, 8))
	all := corpus(t)
	both, onlyGit, extras := 0, 0, 0
	for range runs {
		s := all[r.IntN(len(all))]
		base := strings.ReplaceAll(s.versions[r.IntN(3)], "\r\n", "\n")
		v := versions{base, shake(r, base), shake(r, base)}
		got, ok := checkMerge(t, s.name, v)
		want, clean := gitMerge(t, dir, v)
		switch {
		case ok && clean:
			both++
			if got != want {
				t.Fatalf("%s\nbase\n%s\nours\n%s\ntheirs\n%s\ngot\n%s\ngit\n%s", s.name, v[inBase], v[inOurs], v[inTheirs], got, want)
			}
		case ok:
			extras++
			if j := (&job{kind: kindOf(s.name), left: maxWork}); j.cut(v) == nil || !j.appended() {
				t.Fatalf("%s: git refuses\nbase\n%s\nours\n%s\ntheirs\n%s\ngot\n%s", s.name, v[inBase], v[inOurs], v[inTheirs], got)
			}
		case clean:
			onlyGit++
		}
	}
	t.Logf("%d merged by both, %d only by git, %d extras", both, onlyGit, extras)
	if both < runs/20 {
		t.Fatalf("only %d merged by both", both)
	}
}

func gitMerge(t testing.TB, dir string, v versions) (string, bool) {
	t.Helper()
	args := []string{"merge-file", "-p", "-q"}
	for _, i := range []side{inOurs, inBase, inTheirs} {
		file := filepath.Join(dir, strconv.Itoa(int(i)))
		if err := os.WriteFile(file, []byte(v[i]), 0o600); err != nil {
			t.Fatal(err)
		}
		args = append(args, file)
	}
	merged, err := exec.Command("git", args...).Output()
	return string(merged), err == nil
}

func FuzzMerge(f *testing.F) {
	names := []string{"a.txt", "a.md", "a.csv", "a.json", "a.jsonl", "a.yaml", "a.toml", "a.ipynb", "a.xml", "a.log", "a.tsv"}
	for i, text := range []string{"a\nb\nc\n", "# T\n\n- a\n- b\n", "id,a\n1,2\n2,\"x\ny\"\n", `{"a": [1, {"id": 2}]}`, "{\"id\":1}\n{\"id\":2}\n",
		"a: 1 # c\nb:\n  - x\n  - |\n    t\n", "a = 1\n[b]\nc = \"\"\"\nx\"\"\"\n", `{"cells":[],"nbformat":4}`, "<a>\n<b/>\n</a>\n", "1 a\n2 b\n", "a\tb\n1\t2\n"} {
		f.Add(uint8(i), text, text+"x", "x"+text)
		f.Add(uint8(i), text, strings.Replace(text, "a", "z", 1), strings.Replace(text, "2", "3", 1))
	}
	f.Fuzz(func(t *testing.T, kind uint8, base, ours, theirs string) {
		checkMerge(t, names[int(kind)%len(names)], versions{base, ours, theirs})
	})
}
