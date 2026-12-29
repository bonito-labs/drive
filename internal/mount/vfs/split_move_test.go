package vfs

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// A lost batch answer cannot authorize deleting a file at its new name.
func TestSplitRetryAfterPeerMove(t *testing.T) {
	s := newSplitRig(t)
	s.wire.lose = true
	s.together("drop.txt", "keep.txt")
	s.waitFor("lost reply", func() bool { return s.wire.sent() != "" && s.fs.Status().State == Offline })
	s.rig.drive.partition(true)
	s.do(s.remove("drop.txt"))
	s.do(s.save("keep.txt", "edited"))
	old, err := s.owner.Stat(bg, "drop.txt")
	s.do(err)
	_, err = s.owner.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
		{Kind: api.OpMove, ID: old.ID, Base: old.Rev, To: "moved.txt"},
		{Kind: api.OpPut, Path: "drop.txt", Content: &api.Content{Size: 4, Inline: []byte("peer")}},
	}})
	s.do(err)
	s.wire.mu.Lock()
	s.wire.lose = false
	s.wire.mu.Unlock()
	s.rig.drive.partition(false)
	s.flush()
	h, err := s.owner.History(bg, api.HistoryOptions{ID: old.ID})
	s.do(err)
	if got := kinds(h.Changes); got != "move put" {
		t.Fatalf("moved file history: %s", got)
	}
	equal(t, "mount", s.tree(), map[string]string{"keep.txt": "edited", "moved.txt": "drop.txt", "drop.txt": "peer"})
}
