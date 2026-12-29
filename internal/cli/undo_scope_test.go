package cli

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestUndoAsksAfterSayingWhatItCovers(t *testing.T) {
	r := newRig(t)
	person(t)
	r.write("a.md", "one\n")
	mine := r.drive
	r.agent()
	r.expect(0, "a.md rev 2\n", "", "edit", "a.md", "--old", "one", "--new", "two")
	r.drive = mine

	stdin, typed := io.Pipe()
	defer typed.Close()
	prompt := &asked{question: "Do this?", typed: typed}
	var before string
	prompt.then = func(int) string {
		before = prompt.String()
		return "n\n"
	}
	var out bytes.Buffer
	env := Env{Stdin: stdin, Stdout: &out, Stderr: prompt, Getenv: func(string) string { return "" }}
	status := run(t.Context(), env, []string{"undo", "--by", "codex", "--since", "1h"})
	said, _, found := strings.Cut(before, "Do this?")
	if status != 0 || !found || !strings.Contains(said, "other programs using the same folder") {
		t.Fatalf("status %d, asked after %q", status, before)
	}
}
