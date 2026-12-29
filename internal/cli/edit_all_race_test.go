package cli

import (
	"strings"
	"testing"
)

func TestEditAllConcurrentMatches(t *testing.T) {
	const base = "red\n2\n3\n4\n"
	const theirs = base + "red\n"
	setup := func(t *testing.T) *rig {
		r := newRig(t)
		r.write("a.txt", base)
		r.drive = &racer{r.drive, 1, func() { r.write("a.txt", theirs) }}
		return r
	}
	t.Run("flag", func(t *testing.T) {
		r := setup(t)
		status, out, note := r.cli("", "edit", "a.txt", "--all", "--old=red", "--new=blue")
		if got := r.read("a.txt"); status != 0 || got != "blue\n2\n3\n4\nblue\n" {
			t.Fatalf("status %d, stdout %q, stderr %q, file %q", status, out, note, got)
		}
	})
	t.Run("batch", func(t *testing.T) {
		r := setup(t)
		r.write("b.txt", "draft\n")
		// Replacing both reds makes the final edit ambiguous. Neither file should change.
		batch := `[
			{"path":"b.txt","old":"draft","new":"ready"},
			{"path":"a.txt","old":"2","new":"two"},
			{"path":"a.txt","old":"red","new":"blue","all":true},
			{"path":"a.txt","old":"blue","new":"green"}
		]`
		status, out, note := r.cli(batch, "edit", "--json-edits", "-")
		a, b := r.read("a.txt"), r.read("b.txt")
		if status != 1 || out != "" || !strings.Contains(note, "occurs 2 times") || a != theirs || b != "draft\n" {
			t.Fatalf("status %d, stdout %q, stderr %q, files %q and %q", status, out, note, a, b)
		}
	})
	t.Run("ordinary edit in same batch still merges", func(t *testing.T) {
		r := setup(t)
		r.write("b.txt", "draft\n")
		batch := `[
			{"path":"b.txt","old":"draft","new":"ready","all":true},
			{"path":"a.txt","old":"red","new":"blue"}
		]`
		status, out, note := r.cli(batch, "edit", "--json-edits", "-")
		a, b := r.read("a.txt"), r.read("b.txt")
		if status != 0 || !strings.Contains(out, "a.txt rev 4 merged") || a != "blue\n2\n3\n4\nred\n" || b != "ready\n" {
			t.Fatalf("status %d, stdout %q, stderr %q, files %q and %q", status, out, note, a, b)
		}
	})
}
