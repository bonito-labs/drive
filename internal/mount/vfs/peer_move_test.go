package vfs

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func (s *splitRig) peerChange(ops ...api.Op) api.Entry {
	s.t.Helper()
	r, err := s.owner.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: ops})
	s.do(err)
	return r.Results[0].Entry
}

func delayedPeerRig(t *testing.T, seed api.Op) (*splitRig, chan struct{}, api.Entry) {
	t.Helper()
	agent, owner := splitDrives(t)
	line := &lateFolder{Drive: agent, reply: make(chan struct{})}
	s := &splitRig{owner: owner, agent: agent}
	s.rig = &rig{t: t, name: "ada", dir: t.TempDir(), drive: &flaky{Drive: line}}
	entry := s.peerChange(seed)
	s.open()
	t.Cleanup(func() {
		if s.fs != nil {
			s.fs.Close()
		}
	})
	return s, line.reply, entry
}

// A delete of the old name must not follow a file moved by somebody else.
// Delay the successful create until after the unlink, or lose that reply
// across a journal restart. Also exercise an already acknowledged save.
func TestUnlinkBeforePeerMove(t *testing.T) {
	for _, delivery := range []string{"delayed", "lost", "acknowledged"} {
		for _, action := range []string{"file", "parent", "untouched"} {
			t.Run(delivery+"/"+action, func(t *testing.T) {
				s, reply, parent := delayedPeerRig(t, api.Op{Kind: api.OpMkdir, Path: "box"})
				if delivery == "acknowledged" {
					close(reply)
				}
				const src = "box/a"
				s.do(s.save(src, "A"))
				s.waitFor("save", func() bool { _, err := s.owner.Stat(bg, src); return err == nil })
				file, err := s.owner.Stat(bg, src)
				s.do(err)
				if delivery == "acknowledged" {
					s.flush()
					s.rig.drive.partition(true)
				}
				s.do(s.remove(src))
				if delivery != "delayed" {
					s.do(s.fs.journal.flush(false))
					s.crash()
				}
				want := map[string]string{"box/": ""}
				moved := ""
				switch action {
				case "file":
					moved = "rescued"
					s.peerChange(api.Op{Kind: api.OpMove, ID: file.ID, Base: file.Rev, To: moved},
						api.Op{Kind: api.OpPut, Path: src, Content: &api.Content{Size: 1, Inline: []byte("B")}})
					want[moved], want[src] = "A", "B"
				case "parent":
					moved = "other/a"
					s.peerChange(api.Op{Kind: api.OpMove, ID: parent.ID, Base: parent.Rev, To: "other"})
					want = map[string]string{"other/": "", moved: "A"}
				}
				if delivery != "acknowledged" {
					close(reply)
				}
				if s.fs == nil {
					s.rig.drive.partition(false)
					s.open()
				}
				s.waitFor("news", s.fs.current.Load)
				s.flush()
				s.do(s.fs.catchUp(bg))
				equal(t, "drive", s.drive(), want)
				equal(t, "mount", s.tree(), want)
				if moved != "" {
					got, err := s.owner.Stat(bg, moved)
					s.do(err)
					if got.ID != file.ID || got.CID != file.CID {
						t.Fatalf("changed moved entry: %+v", got)
					}
					// Removing the new name after seeing it is intentional.
					s.do(s.remove(moved))
					s.flush()
					delete(want, moved)
					equal(t, "deliberate delete", s.drive(), want)
				}
			})
		}
	}
}

// The peer moves the entry after planning, before the server receives
// the request. A put follows the ID, but an unlink names the old path.
func TestPeerMoveDuringCommit(t *testing.T) {
	for _, action := range []string{"delete", "edit and unlink", "edit again", "local rename"} {
		t.Run(action, func(t *testing.T) {
			s := newSplitRig(t)
			s.do(s.mkdir("box"))
			s.do(s.save("box/a.txt", "A"))
			s.flush()
			file, err := s.owner.Stat(bg, "box/a.txt")
			s.do(err)
			parent, err := s.owner.Stat(bg, "box")
			s.do(err)
			gate := make(chan struct{})
			line := s.rig.drive
			line.mu.Lock()
			line.hold = gate
			line.mu.Unlock()
			if action == "delete" {
				s.do(s.remove("box/a.txt"))
			} else {
				s.do(s.save("box/a.txt", "EDIT"))
			}
			s.push()
			s.waitFor("planned request", func() bool { return line.held.Load() != 0 })
			e, dst := file, "rescued.txt"
			want := map[string]string{"box/": "", "rescued.txt": "EDIT"}
			switch action {
			case "delete":
				e, dst = parent, "other"
				want = map[string]string{"other/": "", "other/a.txt": "A"}
			case "edit and unlink":
				s.do(s.remove("box/a.txt"))
			case "edit again":
				s.do(s.save("box/a.txt", "LAST"))
				want["rescued.txt"] = "LAST"
			case "local rename":
				s.do(s.move("box/a.txt", "mine.txt"))
				want = map[string]string{"box/": "", "mine.txt": "EDIT"}
			}
			s.peerChange(api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: dst})
			close(gate)
			s.flush()
			s.do(s.fs.catchUp(bg))
			equal(t, "drive", s.drive(), want)
			equal(t, "mount", s.tree(), want)
			got, err := s.owner.StatID(bg, file.ID)
			s.do(err)
			if want[got.Path] == "" || got.Deleted {
				t.Fatalf("original file: %+v", got)
			}
		})
	}
}

// A lost move reply can arrive as news after the unlink. Only the
// local destination was removed, not a later name given by a peer.
func TestUnlinkDuringLocalMove(t *testing.T) {
	for _, where := range []string{"mine", "peer"} {
		t.Run(where, func(t *testing.T) {
			s, reply, _ := delayedPeerRig(t, api.Op{Kind: api.OpPut, Path: "old", Content: &api.Content{Size: 4, Inline: []byte("body")}})
			s.do(s.move("old", "mine"))
			s.push()
			s.waitFor("move", func() bool { _, err := s.owner.Stat(bg, "mine"); return err == nil })
			s.do(s.remove("mine"))
			s.do(s.fs.journal.flush(false))
			s.crash()
			want := map[string]string{}
			if where == "peer" {
				file, err := s.owner.Stat(bg, "mine")
				s.do(err)
				s.peerChange(api.Op{Kind: api.OpMove, ID: file.ID, Base: file.Rev, To: where})
				want[where] = "body"
			}
			close(reply)
			s.open()
			s.waitFor("news", s.fs.current.Load)
			s.flush()
			equal(t, "drive", s.drive(), want)
			equal(t, "mount", s.tree(), want)
		})
	}
}

// The drive asks before taking back a create claimed by two writers.
// This must also hold when the first writer gets a normal late reply.
func TestDelayedSharedCreateUnlink(t *testing.T) {
	s, reply, _ := delayedPeerRig(t, api.Op{Kind: api.OpMkdir, Path: "box"})
	s.do(s.save("a", "A"))
	s.waitFor("save", func() bool { _, err := s.owner.Stat(bg, "a"); return err == nil })
	s.do(s.remove("a"))
	s.peerChange(api.Op{Kind: api.OpPut, Path: "a", Content: &api.Content{Size: 1, Inline: []byte("A")}})
	close(reply)
	s.flush()
	holds, err := s.owner.Holds(bg)
	s.do(err)
	if len(holds) != 1 || holds[0].Reason != api.HeldDeletes {
		t.Fatalf("expected a held delete, got %v", holds)
	}
	equal(t, "drive", s.drive(), map[string]string{"box/": "", "a": "A"})
}
