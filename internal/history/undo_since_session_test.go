package history

import (
	"slices"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func TestUndoSinceSharedSession(t *testing.T) {
	d := newDrive(t)
	other := bob
	other.Session = robot.Session
	d.as(other).write("bob", "at 20")
	d.as(robot).write("ada", "at 10")
	d.as(robot).write("outside", "at 0")
	pages := correctedClock{d}
	preview := func(user string, cutoff int64) (Result, error) {
		since := time.Unix(cutoff, 0)
		s := Selection{Session: robot.Session, User: user, Since: &since}
		return Undo(t.Context(), pages, s, Options{DryRun: true})
	}
	if _, err := preview("", 10); api.CodeOf(err) != api.CodeInvalid {
		t.Errorf("missed a second writer at the cutoff: %v", err)
	}
	if got, err := preview(robot.User, 10); err != nil || !slices.Equal(got.Seqs, []int64{2}) {
		t.Errorf("Ada at the cutoff: %v, %v", got.Seqs, err)
	}
	if got, err := preview("", 11); err != nil || !slices.Equal(got.Seqs, []int64{1}) {
		t.Errorf("only Bob in the window: %v, %v", got.Seqs, err)
	}
	if _, err := preview("", 21); api.CodeOf(err) != api.CodeNotFound {
		t.Errorf("empty window: %v", err)
	}
}
