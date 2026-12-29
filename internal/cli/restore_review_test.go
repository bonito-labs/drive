package cli

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestRestoreConfirmationRejectsNewerWork(t *testing.T) {
	person(t)

	for _, tc := range []struct{ name, path string }{
		{"an added file", "docs/new.md"},
		{"another edit", "docs/a.md"},
		{"an edit of a file that was not listed", "docs/b.md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.write("docs/a.md", "old")
			r.write("docs/b.md", "kept")
			r.write("docs/a.md", "changed")

			stdin, typed := io.Pipe()
			defer typed.Close()
			prompt := &asked{question: "Do this?", typed: typed}
			var last int64
			prompt.then = func(int) string {
				last = r.write(tc.path, "newer work").Rev
				return "y\n"
			}
			var out bytes.Buffer
			env := Env{Stdin: stdin, Stdout: &out, Stderr: prompt, Getenv: func(string) string { return "" }}
			status := run(t.Context(), env, []string{"restore", "--at", "2", "--exact", "docs"})
			if status != ExitConflict || prompt.times != 1 || !strings.Contains(prompt.String(), "Run it again") || out.Len() != 0 {
				t.Fatalf("status %d, prompt %q, result %q", status, prompt, &out)
			}
			if info, err := r.drive.Info(t.Context()); err != nil || info.Seq != last {
				t.Fatalf("drive at %d, want %d: %v", info.Seq, last, err)
			}
			if got := r.read(tc.path); got != "newer work" {
				t.Fatalf("changed file: %q", got)
			}
		})
	}
}

func TestRestoreConfirmationAllowsWorkElsewhere(t *testing.T) {
	person(t)
	r := newRig(t)
	r.write("docs/a.md", "old")
	r.write("docs/a.md", "changed")

	stdin, typed := io.Pipe()
	defer typed.Close()
	prompt := &asked{question: "Do this?", typed: typed}
	prompt.then = func(int) string {
		r.write("other.md", "newer work")
		return "y\n"
	}
	env := Env{Stdin: stdin, Stdout: io.Discard, Stderr: prompt, Getenv: func(string) string { return "" }}
	if status := run(t.Context(), env, []string{"restore", "--at", "1", "--exact", "docs"}); status != 0 {
		t.Fatalf("status %d: %s", status, prompt)
	}
	if got := r.read("docs/a.md"); got != "old" {
		t.Fatalf("%q", got)
	}
}
