package vfs

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// After the reply is lost, rename the whole new folder offline and restart.
// The server should see one move, even when the old name is taken again.
func TestRenameNewFolderAfterLostAnswer(t *testing.T) {
	for _, backend := range []string{"memory", "http"} {
		for _, action := range []string{
			"rename", "edit and move", "reuse", "peer moves parent", "peer moves folder",
			"unlink", "replacement", "unlink and edit", "peer moves parent after unlink",
			"move child out", "rename child",
		} {
			t.Run(backend+"/"+action, func(t *testing.T) {
				testRenameNewFolder(t, backend, action)
			})
		}
	}
}

func testRenameNewFolder(t *testing.T, backend, action string) {
	owner, agent, _ := heldEditDrive(t, backend)
	line := &lossy{Drive: agent, takes: true, lookupOnly: true}
	line.lose.Store(100)
	s := &splitRig{owner: owner, agent: agent}
	s.rig = &rig{t: t, name: "ada", dir: t.TempDir(), drive: &flaky{name: "ada", Drive: line}}
	open := func() {
		var err error
		s.fs, err = Open(bg, Options{Drive: s.rig.drive, Dir: s.dir, Session: "first", Own: func(a api.Actor) bool {
			return a.User == actor("ada").User && a.Label == actor("ada").Label
		}})
		s.do(err)
	}
	t.Cleanup(func() {
		if s.fs != nil {
			s.fs.Close()
		}
	})
	commit := func(ops ...api.Op) []api.OpResult {
		r, err := owner.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: ops})
		s.do(err)
		return r.Results
	}
	stat := func(path string) api.Entry {
		e, err := owner.Stat(bg, path)
		s.do(err)
		return e
	}

	parent := commit(api.Op{Kind: api.OpMkdir, Path: "in"})[0].Entry
	open()
	const old = "in/box"
	func() {
		s.fs.order.Lock()
		defer s.fs.order.Unlock()
		s.atOnce(s.mkdir(old), s.save(old+"/a", "A"), s.save(old+"/b", "B"))
	}()
	s.waitFor("lost batch", func() bool { return line.asked.Load() != nil && s.fs.Status().State == Offline })
	s.rig.drive.partition(true)
	box, a, b := stat(old), stat(old+"/a"), stat(old+"/b")
	if len(line.asked.Load().Ops) != 3 || box.Rev != a.Rev || box.Rev != b.Rev {
		t.Fatal("expected one applied folder batch")
	}
	s.crash()
	line.lose.Store(0)
	open()
	dst := "in/new"
	if action == "edit and move" || action == "peer moves parent" {
		dst = "new"
	}
	want := map[string]string{"in/": "", dst + "/": "", dst + "/a": "A", dst + "/b": "B"}
	if action == "edit and move" {
		s.do(s.save(old+"/a", "EDIT"))
		want[dst+"/a"] = "EDIT"
	}
	s.do(s.move(old, dst))
	aPath := dst + "/a"
	var replacement api.Entry
	switch action {
	case "move child out", "rename child":
		aPath = "outside"
		if action == "rename child" {
			aPath = dst + "/inside"
		}
		s.do(s.move(dst+"/a", aPath))
		delete(want, dst+"/a")
		want[aPath] = "A"
	case "reuse":
		s.do(s.mkdir(old))
		s.do(s.save(old+"/a", "OTHER"))
		want[old+"/"], want[old+"/a"] = "", "OTHER"
	case "peer moves parent":
		commit(api.Op{Kind: api.OpMove, ID: parent.ID, Base: parent.Rev, To: "peer"})
		delete(want, "in/")
		want["peer/"] = ""
	case "peer moves folder":
		commit(api.Op{Kind: api.OpMove, ID: box.ID, Base: box.Rev, To: "peer"})
		want["peer/"], want["peer/a"], want["peer/b"] = "", "A", "B"
	case "unlink and edit", "peer moves parent after unlink":
		s.do(s.remove(dst + "/a"))
		s.do(s.save(dst+"/b", "EDIT"))
		delete(want, dst+"/a")
		want[dst+"/b"] = "EDIT"
		if action == "peer moves parent after unlink" {
			commit(api.Op{Kind: api.OpMove, ID: parent.ID, Base: parent.Rev, To: "peer"})
			// The guarded delete must not follow a change of path by a peer.
			dst = "peer/new"
			aPath = dst + "/a"
			want = map[string]string{"peer/": "", dst + "/": "", dst + "/a": "A", dst + "/b": "EDIT"}
		}
	case "unlink", "replacement":
		s.do(s.remove(dst + "/a"))
		if action == "unlink" {
			delete(want, dst+"/a")
		} else {
			replacement = commit(api.Op{Kind: api.OpDelete, ID: a.ID, Base: a.Rev},
				api.Op{Kind: api.OpPut, Path: a.Path, Content: &api.Content{Size: 1, Inline: []byte("A")}})[1].Entry
		}
	}
	s.do(s.fs.journal.flush(false))
	s.crash()
	s.rig.drive.partition(false)
	open()
	s.waitFor("reconnect", s.fs.current.Load)
	s.flush()
	equal(t, "drive", s.drive(), want)
	equal(t, "local", s.tree(), want)
	if action == "unlink and edit" || action == "peer moves parent after unlink" {
		s.do(s.fs.journal.flush(false))
		s.crash()
		open()
		s.waitFor("second reconnect", s.fs.current.Load)
		s.flush()
		equal(t, "drive after restart", s.drive(), want)
		equal(t, "local after restart", s.tree(), want)
		if st := s.fs.Status(); st.Unsent != 0 || len(st.Held)+len(st.Conflicts) != 0 {
			t.Fatalf("not settled after restart: %+v", st)
		}
	}
	if line.replayed.Load() {
		t.Error("replayed the original create")
	}
	if action == "peer moves folder" {
		dst = "peer"
		aPath = dst + "/a"
	}
	if stat(dst).ID != box.ID || stat(dst+"/b").ID != b.ID {
		t.Error("folder or sibling got a new ID")
	}
	h, err := owner.History(bg, api.HistoryOptions{ID: box.ID})
	s.do(err)
	if got := kinds(h.Changes); got != "move mkdir" {
		t.Errorf("folder history %q", got)
	}
	switch action {
	case "replacement":
		if got := stat(dst + "/a"); got.ID != replacement.ID || got.Rev != replacement.Rev || got.ID == a.ID {
			t.Error("changed the replacement file")
		}
	case "unlink", "unlink and edit":
		h, err := owner.History(bg, api.HistoryOptions{ID: a.ID})
		s.do(err)
		if got := kinds(h.Changes); got != "delete put" {
			t.Errorf("unlinked child history %q", got)
		}
	default:
		if stat(aPath).ID != a.ID {
			t.Error("first child got a new ID")
		}
	}
}
