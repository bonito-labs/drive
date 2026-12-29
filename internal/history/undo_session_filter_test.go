package history

import (
	"slices"
	"strings"
	"testing"
)

// A client can send both the session and the commits shown for one change.
// The other saves in that session must stay outside the stated scope.
func TestUndoSessionWithSelectedCommits(t *testing.T) {
	d := newDrive(t)
	d.write("order.txt", "quantity: 400\n")
	a := d.as(robot)
	move := a.move("order.txt", "print-order.txt")
	edit := a.write("print-order.txt", "quantity: 1400\n")
	s := Selection{Session: robot.Session, Seqs: []int64{edit}}
	one, err := Undo(t.Context(), d, s, Options{DryRun: true})
	if err != nil || !slices.Equal(one.Seqs, s.Seqs) || steps(one.Done) != "reverted print-order.txt" {
		t.Fatalf("one change: %+v, %v", one, err)
	}
	all, err := Undo(t.Context(), d, Selection{Session: robot.Session}, Options{DryRun: true})
	if err != nil || !slices.Equal(all.Seqs, []int64{move, edit}) || steps(all.Done) != "reverted order.txt" {
		t.Fatalf("whole session: %+v, %v", all, err)
	}
	if !strings.Contains(one.Scope, "selected") || strings.Contains(one.Scope, "every save recorded") || !strings.Contains(one.Scope, robot.Session) ||
		!strings.Contains(one.Scope, "other programs") || strings.Contains(one.Scope, "everything saved") {
		t.Fatalf("selected %v of %v, got %q", one.Seqs, all.Seqs, one.Scope)
	}
}
