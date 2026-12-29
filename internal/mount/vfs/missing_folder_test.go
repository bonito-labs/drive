package vfs

import "testing"

// A crash before delivery leaves a receipt here but no answer on the drive.
// Replanning must still publish the folder and its contents together.
func TestMissingFolderAnswerKeepsBatch(t *testing.T) {
	s := newSplitRig(t)
	s.rig.drive.hold = make(chan struct{})
	func() {
		s.fs.order.Lock()
		defer s.fs.order.Unlock()
		s.atOnce(s.mkdir("box"), s.save("box/a", "A"), s.save("box/b", "B"))
	}()
	s.waitFor("outgoing batch", func() bool { return s.rig.drive.held.Load() > 0 })
	s.crash()
	s.rig.drive.hold = nil
	s.open()
	s.flush()

	info, err := s.owner.Info(bg)
	s.do(err)
	if info.Seq != 1 || s.requests() != 1 {
		t.Fatalf("expected one atomic save, got sequence %d and saves %q", info.Seq, s.wire.sent())
	}
	equal(t, "drive", s.drive(), map[string]string{"box/": "", "box/a": "A", "box/b": "B"})
}
