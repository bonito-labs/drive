package vfs

import (
	"maps"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// The writer edits a file offline. Its old ID is deleted and a different
// file takes its name. Only creating the conflict copy requires approval.
func TestHeldCopyAfterReplacement(t *testing.T) {
	const path = "notes.txt"
	for _, backend := range []string{"memory", "http"} {
		for _, decision := range []string{"approve", "open writer", "later write", "refuse", "copy replaced", "copy changed", "copy deleted", "ordinary"} {
			t.Run(backend+"/"+decision, func(t *testing.T) {
				owner, agent, _ := heldEditDrive(t, backend)
				s := &splitRig{owner: owner, agent: agent}
				s.rig = &rig{t: t, name: "ada", dir: t.TempDir(), drive: &flaky{Drive: agent}}
				commit := func(op api.Op) api.Entry {
					t.Helper()
					r, err := owner.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{op}})
					s.do(err)
					return r.Results[0].Entry
				}
				create := func(p, text string) api.Entry {
					return commit(api.Op{Kind: api.OpPut, Path: p, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}})
				}
				replace := func(e api.Entry, text string) api.Entry {
					commit(api.Op{Kind: api.OpDelete, ID: e.ID, Base: e.Rev})
					return create(e.Path, text)
				}
				seed := create(path, "A")
				_, err := owner.SetRules(bg, api.Rules{Rules: []api.Rule{{ID: "own", What: []api.Act{api.ActCreate}, Effect: api.RuleHold}}})
				s.do(err)
				s.open()
				t.Cleanup(func() {
					if s.fs != nil {
						s.fs.Close()
					}
				})
				s.waitFor("seed", s.fs.current.Load)
				s.rig.drive.partition(true)
				s.do(s.save(path, "EDIT"))
				s.do(s.fs.Close())
				s.rig.drive.partition(false)
				reopen := func() {
					s.open()
					s.waitFor("catch up", s.fs.current.Load)
					s.fs.checkHeld(bg)
					s.settle()
				}
				checkID := func(p, id string) {
					t.Helper()
					e, err := owner.Stat(bg, p)
					s.do(err)
					ino, err := s.walk(p)
					s.do(err)
					s.fs.mu.Lock()
					defer s.fs.mu.Unlock()
					if e.ID != id || s.fs.nodes[ino] != s.fs.byID[id] {
						t.Fatalf("%s has the wrong identity", p)
					}
				}
				if decision == "ordinary" {
					reopen()
					checkID(path, seed.ID)
					s.flush()
					equal(t, "ordinary edit", s.drive(), map[string]string{path: "EDIT"})
					equal(t, "local", s.tree(), s.drive())
					return
				}

				peer := replace(seed, "PEER")
				reopen()
				copyPath := s.asked()
				id := s.holds()[copyPath]
				if id == "" || copyPath == path || s.held(path) != id || s.tree()[path] != "EDIT" || peer.ID == seed.ID {
					t.Fatalf("expected a held copy, got %q, local %q, hold %q", copyPath, s.tree(), s.held(path))
				}
				if decision == "open writer" {
					ino, err := s.walk(path)
					s.do(err)
					s.do(s.fs.Open(bg, ino, true))
					s.approve(id)
					s.flush()
					c, err := owner.Stat(bg, copyPath)
					s.do(err)
					s.do(s.fs.Write(bg, ino, []byte("NEXT"), 0))
					s.fs.Release(bg, ino, true)
					s.flush()
					checkID(path, peer.ID)
					checkID(copyPath, c.ID)
					equal(t, "open writer", s.drive(), map[string]string{path: "PEER", copyPath: "NEXT"})
					equal(t, "local", s.tree(), s.drive())
					return
				}
				if decision == "later write" {
					// A crash after an in-place write can leave the old receipt
					// in the journal alongside the new bytes on disk.
					s.rig.drive.partition(true)
					s.do(s.fs.journal.flush(false))
					ino, err := s.walk(path)
					s.do(err)
					s.do(s.fs.Write(bg, ino, []byte("LATE"), 0))
					s.crash()
					s.rig.drive.partition(false)
				} else {
					s.do(s.fs.Close())
				}
				_, err = apitest.Settle(bg, owner, id, decision != "refuse")
				s.do(err)
				remote := map[string]string{path: "PEER"}
				local := map[string]string{path: "EDIT"}
				hold, left := saidNo, 1
				var copyID string
				if decision != "refuse" {
					c, err := owner.Stat(bg, copyPath)
					s.do(err)
					if c.CopyOf != peer.ID || c.ID == peer.ID || c.ID == seed.ID {
						t.Fatal("bad conflict identity")
					}
					remote[copyPath] = "EDIT"
					copyID, hold = c.ID, keptAfterDelete
					switch decision {
					case "later write":
						local[path], local[copyPath] = "LATE", "EDIT"
					case "copy replaced":
						copyID = replace(c, "EDIT").ID // same bytes, another entry
						local[copyPath] = "EDIT"
					case "copy changed":
						commit(api.Op{Kind: api.OpPut, ID: c.ID, Base: c.Rev, Content: &api.Content{Size: 4, Inline: []byte("MORE")}})
						local[copyPath], remote[copyPath] = "MORE", "MORE"
					case "copy deleted":
						commit(api.Op{Kind: api.OpDelete, ID: c.ID, Base: c.Rev})
						delete(remote, copyPath)
						copyID = ""
					default:
						local, hold, left = maps.Clone(remote), "", 0
					}
				}
				for i := range 2 {
					if i != 0 {
						s.do(s.fs.Close())
					}
					reopen()
					e, err := owner.Stat(bg, path)
					s.do(err)
					if e.ID != peer.ID || e.Rev != peer.Rev {
						t.Fatal("peer changed")
					}
					equal(t, "remote", s.drive(), remote)
					equal(t, "local", s.tree(), local)
					if st := s.fs.Status(); st.Unsent != left || s.held(path) != hold || len(s.holds()) != 0 {
						t.Fatalf("hold %q, unsent %d, waiting %q", s.held(path), st.Unsent, s.asked())
					}
					if copyID != "" {
						checkID(copyPath, copyID)
					}
					if decision == "approve" {
						checkID(path, peer.ID)
					}
				}
				switch decision {
				case "approve":
					s.do(s.save(copyPath, "NEXT"))
					s.flush()
					checkID(copyPath, copyID)
				case "refuse":
					ino, err := s.walk(path)
					s.do(err)
					s.do(s.fs.Write(bg, ino, []byte("NEXT"), 0))
					s.do(s.fs.Sync(bg, ino))
					s.settle()
					copyPath = s.asked()
					next := s.holds()[copyPath]
					if next == "" || next == id || s.held(path) != next {
						t.Fatal("the new save needs its own decision")
					}
					s.approve(next)
					s.flush()
				default:
					return
				}
				checkID(path, peer.ID)
				equal(t, "later save", s.drive(), map[string]string{path: "PEER", copyPath: "NEXT"})
				equal(t, "later local", s.tree(), s.drive())
			})
		}
	}
}
