package history

import (
	"strings"
	"testing"
)

func TestUndoSaysWhoseSavesItCovers(t *testing.T) {
	d := newDrive(t)
	mine := d.as(robot).write("a.md", "1\n")
	d.as(robot).write("b.md", "2\n")
	if got := d.undo(Selection{Seqs: []int64{mine}}).Scope; got != "" {
		t.Fatalf("exact commits: %q", got)
	}
	for _, s := range []Selection{{Session: "s1"}, {User: robot.User, Label: robot.Label}} {
		d.as(robot).write("c.md", "3\n")
		got := d.undo(s).Scope
		for _, part := range []string{"every ", "folder", "sign-in", "other programs using the same folder", robot.Label} {
			if !strings.Contains(got, part) {
				t.Fatalf("%+v: no %q in %q", s, part, got)
			}
		}
	}
}
