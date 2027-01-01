package cli

import (
	"strings"
	"testing"
)

func TestRestoreToRootDoesNotRestoreInPlace(t *testing.T) {
	r := newRig(t)
	r.write("a/note", "old")
	r.write("a/note", "current")
	for _, to := range []string{"/", ".", ""} {
		r.expect(ExitUsage, "", "--to needs", "restore", "--rev", "1", "--to", to, "a/note")
		r.expect(0, "current", "", "cat", "a/note")
	}
}

func TestRestoreToATakenPlaceSaysSoBeforehand(t *testing.T) {
	r := newRig(t)
	r.write("a/Note.txt", "one")
	r.expect(0, "", "Deleted", "rm", "a/Note.txt")
	r.write("a/note.txt", "two")
	r.write("b/f", "one")
	r.expect(0, "", "Deleted", "rm", "-r", "b")
	r.write("G/g", "new")
	for _, c := range []struct{ from, to, row string }{
		{"a/Note.txt", "a/NOTE.TXT", "a/NOTE.TXT  a/note.txt is already there."},
		{"a/Note.txt", "A/x", "A/x  a is already there."},
		{"a/Note.txt", "a/note.txt/x", "a/note.txt/x  a/note.txt is already there."},
		{"b", "G", "G  G is already there."},
		{"b", "g", "g  G is already there."},
	} {
		for _, dry := range []bool{true, false} {
			args, want := []string{"restore", "--to", c.to, c.from}, ExitConflict
			if dry {
				args, want = append(args, "--dry-run"), 0
			}
			status, out, errOut := r.cli("", args...)
			if status != want || !strings.Contains(out+errOut, c.row) {
				t.Errorf("%v: status %d\n%s%s", args, status, out, errOut)
			}
		}
	}
}
