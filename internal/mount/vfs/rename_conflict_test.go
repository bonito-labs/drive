package vfs

import (
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/names"
)

func TestRenameDuringConflictingFirstPush(t *testing.T) {
	t.Parallel()
	renameDuringFirstPush(t, false)
}

func TestRenameDuringRepeatedConflict(t *testing.T) {
	t.Parallel()
	renameDuringFirstPush(t, true)
}

func renameDuringFirstPush(t *testing.T, existingCopy bool) {
	t.Helper()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	var prior string
	if existingCopy {
		now := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)
		m.SetClock(func() time.Time { return now })
		prior = names.Conflict("notes.txt", actor("ada").Label, now.Format(time.DateOnly), 1)
		a.do(a.save(prior, "\x00 from ada"))
		a.flush()
	}
	gate := make(chan struct{})
	a.drive.mu.Lock()
	a.drive.hold = gate
	a.drive.mu.Unlock()
	a.do(a.save("notes.txt", "\x00 from ada"))
	a.waitFor("commit on its way", func() bool { return a.drive.held.Load() > 0 })
	b.do(b.save("notes.txt", "\x00 from bob"))
	b.flush()
	a.do(a.move("notes.txt", "ideas.txt"))
	close(gate)
	a.flush()

	want := map[string]string{"notes.txt": "\x00 from bob", "ideas.txt": "\x00 from ada"}
	if existingCopy {
		want[prior] = "\x00 from ada"
	}
	equal(t, "server", server(t, m), want)
	a.waitFor("all news", func() bool { return a.fs.Seq() == a.seq(m) })
	equal(t, "mount", a.tree(), want)
}
