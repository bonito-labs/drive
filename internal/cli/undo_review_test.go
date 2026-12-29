package cli

import (
	"io"
	"strings"
	"testing"
)

func TestUndoConfirmationRejectsChangedRevision(t *testing.T) {
	r := newRig(t)
	r.write("draft.md", "draft")
	r.expect(0, "draft.md -> report.md\n", "", "mv", "draft.md", "report.md")
	person(t)
	stdin, typed := io.Pipe()
	defer typed.Close()
	prompt := &asked{question: "Do this?", typed: typed}
	prompt.then = func(int) string {
		r.write("report.md", "finished")
		return "y\n"
	}
	env := Env{Stdin: stdin, Stdout: io.Discard, Stderr: prompt, Getenv: func(string) string { return "" }}
	status := run(t.Context(), env, []string{"undo", "--json", "2"})
	if status != ExitConflict || prompt.times != 1 || !strings.Contains(prompt.String(), "Review it again") {
		t.Fatalf("status %d, asked %d times: %s", status, prompt.times, prompt)
	}
	if got := r.read("report.md"); got != "finished" {
		t.Fatalf("changed file: %q", got)
	}
}
