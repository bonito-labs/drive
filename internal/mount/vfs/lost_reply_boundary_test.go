package vfs

import (
	"testing"

	"github.com/bonito-labs/drive/internal/mount/fsys"
)

func TestOfflineRmdirAfterLostReply(t *testing.T) {
	agent, owner := splitDrives(t)
	line := &lossy{Drive: agent, takes: true, lookupOnly: true}
	line.lose.Store(100)
	s := &splitRig{agent: agent, owner: owner}
	s.rig = &rig{t: t, name: "ada", dir: t.TempDir(), drive: &flaky{name: "ada", Drive: line}}
	s.open()
	t.Cleanup(func() {
		if s.fs != nil {
			s.fs.Close()
		}
	})
	s.do(s.mkdir("box"))
	s.waitFor("lost mkdir", func() bool { return line.asked.Load() != nil && s.fs.Status().State == Offline })
	_, err := owner.Stat(bg, "box")
	s.do(err)
	s.rig.drive.partition(true)
	s.crash()
	line.lose.Store(0)
	s.open()
	s.do(s.fs.Rmdir(bg, fsys.Root, "box"))
	s.do(s.fs.journal.flush(false))
	s.crash()
	s.rig.drive.partition(false)
	s.open()
	s.waitFor("reconnect", s.fs.current.Load)
	s.flush()
	equal(t, "drive", s.drive(), map[string]string{})
	equal(t, "mount", s.tree(), map[string]string{})
	if line.replayed.Load() {
		t.Fatal("replayed deleted mkdir")
	}
}
