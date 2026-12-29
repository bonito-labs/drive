package vfs

import (
	"errors"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// Lose the first reply, then delete one child after reopening offline.
// Approval names the original batch, even if the file has since changed.
func TestDeleteAfterFolderRestart(t *testing.T) {
	for _, what := range []string{"approved", "moved", "replaced", "shared"} {
		t.Run(what, func(t *testing.T) {
			s := newSplitRig(t, "box/*.txt")
			s.wire.mu.Lock()
			s.wire.lose = true
			s.wire.mu.Unlock()
			func() {
				s.fs.order.Lock()
				defer s.fs.order.Unlock()
				s.atOnce(s.mkdir("box"), s.save("box/a.txt", "A"), s.save("box/b.txt", "B"))
			}()
			var id string
			s.waitFor("folder approval", func() bool {
				id = s.holds()["box/a.txt+box/b.txt"]
				return id != ""
			})
			s.rig.drive.partition(true)
			s.crash()
			s.wire.lose = false
			s.open()
			s.do(s.remove("box/a.txt"))
			s.crash() // The delete must survive another restart too.

			if what == "shared" {
				q := s.wire.saves[0]
				q.Key, q.Session = api.NewKey(), "other"
				_, err := s.agent.Commit(bg, q)
				var held *api.Error
				if !errors.As(err, &held) || held.Hold != id {
					t.Fatalf("not a shared hold: %v", err)
				}
			}
			_, err := apitest.Settle(bg, s.owner, id, true)
			s.do(err)
			e, err := s.owner.Stat(bg, "box/a.txt")
			s.do(err)
			want := map[string]string{"box/": "", "box/b.txt": "B"}
			switch what {
			case "moved":
				_, err = s.owner.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
					{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: "away.txt"},
				}})
				s.do(err)
				want["away.txt"] = "A"
			case "replaced":
				_, err = s.owner.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
					{Kind: api.OpDelete, ID: e.ID, Base: e.Rev},
					{Kind: api.OpPut, Path: e.Path, Content: &api.Content{Size: 1, Inline: []byte("A")}},
				}})
				s.do(err)
				want[e.Path] = "A"
			}

			s.rig.drive.partition(false)
			s.open()
			s.waitFor("news", s.fs.current.Load)
			left := s.settle()
			if what == "shared" {
				holds, err := s.owner.Holds(bg)
				s.do(err)
				if len(holds) != 1 || holds[0].Reason != api.HeldDeletes {
					t.Fatalf("expected a guarded delete, got %v", holds)
				}
				want[e.Path] = "A"
			} else {
				if left != 0 {
					t.Fatalf("%d changes left: %+v", left, s.fs.Status())
				}
				equal(t, "mount", s.tree(), want)
			}
			equal(t, "drive", s.drive(), want)
		})
	}
}
