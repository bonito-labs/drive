package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every example in the help of ls, cat and put runs and does what it shows.
func TestFileHelpExamples(t *testing.T) {
	r := newRig(t)
	t.Chdir(t.TempDir())
	if err := os.WriteFile("report.pdf", []byte("pdf"), 0o644); err != nil {
		t.Fatal(err)
	}
	log := strings.Repeat("a", 904) + strings.Repeat("b", 4096)
	notes := strings.Repeat("early\n", 9) + strings.Repeat("shown\n", 11) + "late\n"
	r.write("docs/a.md", "hello")
	r.write("logs/build.log", log)
	r.write("notes.md", notes)
	r.write("status/last-run.txt", "yesterday\n")
	for rev := int64(0); rev < 120; {
		rev = r.write("tick", strings.Repeat(".", int(rev)+1)).Rev
	}
	r.write("later", "x")

	examples := map[string]func(out string) bool{
		"bonito ls -l docs": func(out string) bool {
			return strings.HasPrefix(out, "         5  ") && strings.HasSuffix(out, " 1  a.md\n")
		},
		"bonito ls -r --as-of 120": func(out string) bool {
			return out == "docs/\ndocs/a.md\nlogs/\nlogs/build.log\nnotes.md\nstatus/\nstatus/last-run.txt\ntick\n"
		},
		"bonito cat --lines 10:20 notes.md":          func(out string) bool { return out == strings.Repeat("shown\n", 11) },
		"bonito cat --bytes -4096 logs/build.log":    func(out string) bool { return out == strings.Repeat("b", 4096) },
		"bonito put report.pdf reports/":             func(string) bool { return r.read("reports/report.pdf") == "pdf" },
		"bonito put --replace - status/last-run.txt": func(string) bool { return r.read("status/last-run.txt") == "today\n" },
	}
	for _, name := range []string{"ls", "cat", "put"} {
		_, usage, _ := r.cli("", name, "--help")
		found := 0
		for line := range strings.Lines(usage) {
			line = strings.TrimPrefix(strings.TrimSpace(line), "date | ")
			if !strings.HasPrefix(line, "bonito "+name+" ") || strings.Contains(line, "[") {
				continue
			}
			found++
			check := examples[line]
			if check == nil {
				t.Errorf("%q has no check here", line)
				continue
			}
			status, out, errOut := r.cli("today\n", strings.Fields(line)[1:]...)
			if status != 0 || errOut != "" || !check(out) {
				t.Errorf("%q: status %d, stdout %q, stderr %q", line, status, out, errOut)
			}
		}
		if found != 2 {
			t.Errorf("%s --help: %d examples, want 2", name, found)
		}
	}
}

// What the help of put says about REMOTE, and about files that are there.
func TestPutHelpPlaces(t *testing.T) {
	r := newRig(t)
	t.Chdir(t.TempDir())
	if err := os.MkdirAll(filepath.Join("proj", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.txt", "b.txt", "proj/x.txt"} {
		if err := os.WriteFile(name, []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r.expect(0, "copy/x.txt rev 1\n", "", "put", "-r", "proj", "copy")
	r.expect(0, "copy/proj/x.txt rev 2\n", "", "put", "-r", "proj", "copy")
	r.expect(0, "new/proj/x.txt rev 3\n", "", "put", "-r", "proj", "new/")
	r.expect(0, "proj/x.txt rev 4\n", "", "put", "-r", "proj")
	r.expect(3, "", "nothing there", "stat", "proj/empty")
	r.expect(0, "copy/a.txt rev 5\n", "", "put", "a.txt", "copy")
	r.expect(0, "copy/name rev 6\n", "", "put", "a.txt", "copy/name")

	r.write("two/b.txt", "theirs")
	r.expect(4, "", "two/b.txt is already there", "put", "a.txt", "b.txt", "two/")
	r.expect(3, "", "nothing there", "stat", "two/a.txt")
}
