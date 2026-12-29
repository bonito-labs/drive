package cli

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestUndoConfirmationRejectsChangedText(t *testing.T) {
	person(t)

	const current = "copies 50\nproof ready\nink green\nfinish gloss\ntrim 4\n"
	for _, tc := range []struct {
		name, later string
		sameSession bool
	}{
		{"same merge summary", strings.Replace(current, "green", "gold", 1), false},
		{"overlap", strings.Replace(current, "trim 4", "trim 8", 1), false},
		{"same session", strings.Replace(current, "green", "gold", 1), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.write("order.txt", "copies 10\nproof ready\nink blue\nfinish gloss\ntrim 2\n")
			owner := r.drive
			r.agent()
			r.seed, r.drive = r.drive, owner
			r.write("order.txt", "copies 50\nproof ready\nink blue\nfinish gloss\ntrim 4\n")
			r.write("ticket.txt", "queued")
			agent := r.seed
			r.seed = owner
			r.write("order.txt", current)

			stdin, typed := io.Pipe()
			defer typed.Close()
			prompt := &asked{question: "Do this?", typed: typed}
			var last int64
			prompt.then = func(int) string {
				if tc.sameSession {
					r.seed = agent
				}
				last = r.write("order.txt", tc.later).Rev
				return "y\n"
			}
			var out bytes.Buffer
			env := Env{Stdin: stdin, Stdout: &out, Stderr: prompt, Getenv: func(string) string { return "" }}
			status := run(t.Context(), env, []string{"undo", "--session", "s9"})
			before, after, _ := strings.Cut(prompt.String(), "Do this?")
			if prompt.times != 1 || !strings.Contains(before, "order.txt") || !strings.Contains(before, "ticket.txt") ||
				status != ExitConflict || !strings.Contains(after, "Review it again") || out.Len() != 0 {
				t.Fatalf("status %d, prompt %q, result %q", status, prompt, &out)
			}
			if info, err := r.drive.Info(t.Context()); err != nil || info.Seq != last {
				t.Fatalf("drive at %d, want %d: %v", info.Seq, last, err)
			}
			if r.read("order.txt") != tc.later || r.read("ticket.txt") != "queued" {
				t.Fatal("undo changed a file after the preview changed")
			}
		})
	}
}
