package vfs

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// The mount never learned the ID of the file that was moved offline.
func TestMoveChildAfterLostFolderAnswer(t *testing.T) {
	for _, backend := range []string{"memory", "http"} {
		for _, answer := range []string{"applied", "approved", "refused"} {
			for _, action := range []string{
				"move", "rename", "before restart", "edit then move", "move then edit",
				"two restarts", "peer rename", "peer edit", "replacement",
			} {
				if answer == "refused" && action != "move" {
					continue
				}
				t.Run(backend+"/"+answer+"/"+action, func(t *testing.T) {
					testMovedChild(t, backend, answer, action)
				})
			}
		}
	}
}

func testMovedChild(t *testing.T, backend, answer, action string) {
	owner, agent, _ := heldEditDrive(t, backend)
	line := &lossy{Drive: agent, takes: true}
	line.lose.Store(100) // lose replies until the mount stops
	s := &splitRig{owner: owner, agent: agent}
	s.rig = &rig{t: t, name: "ada", dir: t.TempDir(), drive: &flaky{name: "ada", Drive: line}}
	if answer != "applied" {
		_, err := owner.SetRules(bg, api.Rules{Rules: []api.Rule{{ID: "own", What: []api.Act{api.ActCreate}, Where: []string{"box/*.txt"}, Effect: api.RuleHold}}})
		s.do(err)
	}
	s.open()
	t.Cleanup(func() {
		if s.fs != nil {
			s.fs.Close()
		}
	})

	const src = "box/a.txt"
	dst := "outside.txt"
	if action == "rename" {
		dst = "box/new.md"
	}
	func() {
		s.fs.order.Lock()
		defer s.fs.order.Unlock()
		s.atOnce(s.mkdir("box"), s.save(src, "A"), s.save("box/b.txt", "A"))
	}()
	s.waitFor("lost folder answer", func() bool { return line.asked.Load() != nil })
	if len(line.asked.Load().Ops) != 3 {
		t.Fatal("expected one folder batch")
	}

	s.rig.drive.partition(true)
	if action == "before restart" {
		s.do(s.move(src, dst))
		s.do(s.fs.journal.flush(false))
	}
	s.crash()
	line.lose.Store(0)
	s.open()
	want := map[string]string{"box/": "", "box/b.txt": "A", dst: "A"}
	if action == "edit then move" {
		s.do(s.save(src, "EDIT"))
		want[dst] = "EDIT"
	}
	if action != "before restart" {
		s.do(s.move(src, dst))
	}
	if action == "two restarts" {
		s.do(s.fs.journal.flush(false))
		s.crash()
		s.open()
	}
	if action == "move then edit" {
		s.do(s.save(dst, "EDIT"))
		want[dst] = "EDIT"
	}

	if answer != "applied" {
		_, err := apitest.Settle(bg, owner, s.holds()["box/a.txt+box/b.txt"], answer == "approved")
		s.do(err)
	}
	var original, peer api.Entry
	if answer != "refused" {
		var err error
		original, err = owner.Stat(bg, src)
		s.do(err)
	}
	commit := func(op api.Op) api.Entry {
		r, err := owner.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{op}})
		s.do(err)
		return r.Results[0].Entry
	}
	switch action {
	case "peer rename":
		peer = commit(api.Op{Kind: api.OpMove, ID: original.ID, Base: original.Rev, To: "peer.txt"})
		want["peer.txt"] = "A"
	case "peer edit":
		peer = commit(api.Op{Kind: api.OpPut, ID: original.ID, Base: original.Rev, Content: &api.Content{Size: 4, Inline: []byte("PEER")}})
		want[src] = "PEER"
	case "replacement":
		commit(api.Op{Kind: api.OpDelete, ID: original.ID, Base: original.Rev})
		peer = commit(api.Op{Kind: api.OpPut, Path: src, Content: &api.Content{Size: 1, Inline: []byte("A")}})
		if peer.ID == original.ID {
			t.Fatal("expected a different ID")
		}
		want[src] = "A"
	}

	s.rig.drive.partition(false)
	nudge(s.fs.prod)
	s.waitFor("reconnect", s.fs.current.Load)
	left := s.settle()
	if answer == "refused" {
		equal(t, "local", s.tree(), want)
		equal(t, "drive", s.drive(), map[string]string{dst: "A"})
		s.check("sibling", s.held("box/b.txt"), saidNo)
		s.check("holds", s.asked(), "")
		return
	}
	moved, err := owner.Stat(bg, dst)
	s.do(err)
	if peer.ID == "" && moved.ID != original.ID {
		t.Errorf("move got ID %s, want original %s", moved.ID, original.ID)
	}
	if peer.ID != "" {
		got, err := owner.Stat(bg, peer.Path)
		s.do(err)
		if got.ID != peer.ID || got.Rev != peer.Rev {
			t.Errorf("changed peer entry %s", peer.Path)
		}
	}
	if left != 0 || s.asked() != "" {
		t.Errorf("%d unsent, holds %q", left, s.asked())
	}
	equal(t, "drive", s.drive(), want)
	equal(t, "local", s.tree(), want)
}
