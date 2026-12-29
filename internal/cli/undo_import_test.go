package cli

import (
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/history"
)

func TestUndoPreviewOfImportedSession(t *testing.T) {
	needGit(t)
	repo := folder(t, map[string]string{"src/main.go": "package main\n", "README.md": "first\n"})
	gitRun(t, repo, "init", "-q")
	gitRun(t, repo, "add", "src")
	gitRun(t, repo, "commit", "-qm", "start", "--author=Sam <sam@example.org>")
	gitRun(t, repo, "add", "README.md")
	gitRun(t, repo, "commit", "-qm", "document", "--author=Kit <kit@example.org>")

	r := newRig(t)
	for range 2 {
		if status, out, stderr := r.cli("", "import", "--git", repo); status != 0 || r.seq() != 2 {
			t.Fatalf("import: %d %q %q", status, out, stderr)
		}
	}
	r.expect(0, "README.md rev 3\n", "", "edit", "README.md", "--old", "first", "--new", "later")
	person(t)
	old := isOutTerminal
	isOutTerminal = func(io.Writer) bool { return true }
	t.Cleanup(func() { isOutTerminal = old })

	status, out, prompt := r.cli("n\n", "undo", "--session", "s-1")
	before, _, asked := strings.Cut(prompt, "Do this?")
	if status != 0 || out != "" || !asked || r.seq() != 3 || r.read("README.md") != "later\n" {
		t.Fatalf("cancel: %d %q %q", status, out, prompt)
	}
	for _, want := range []string{
		"1  imported by Bo", "2  imported by Bo", "3  Bo", "2 imported commits", "original author",
		"move imported files to the trash", "To keep the imports", "bonito undo N", "src/main.go", "README.md",
	} {
		if !strings.Contains(before, want) {
			t.Fatalf("missing %q before asking: %q", want, before)
		}
	}
	status, out, stderr := r.cli("", "undo", "--session", "s-1", "--in", "src", "--dry-run")
	if status != 0 || stderr != "" || !strings.Contains(out, "1 imported commit") || strings.Contains(out, "2  imported") {
		t.Fatalf("folder: %d %q %q", status, out, stderr)
	}
	status, out, stderr = r.cli("", "undo", "--session", "s-1", "--dry-run", "--json")
	var plan history.Result
	if status != 0 || stderr != "" || strings.Contains(out, "imported") ||
		json.Unmarshal([]byte(out), &plan) != nil || !slices.Equal(plan.Seqs, []int64{1, 2, 3}) {
		t.Fatalf("JSON: %d %q %q", status, out, stderr)
	}
	status, _, prompt = r.cli("y\n", "undo", "3")
	if status != 0 || strings.Contains(prompt, "imported") || r.read("README.md") != "first\n" || r.read("src/main.go") != "package main\n" {
		t.Fatalf("later commit only: %d %q", status, prompt)
	}
}
