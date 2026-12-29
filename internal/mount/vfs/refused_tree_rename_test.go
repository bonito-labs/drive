package vfs

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// A folder rename is a new request for that folder, not for its contents.
// It must make no difference when the writer learns of the refusal.
func TestRefusedTreeRename(t *testing.T) {
	for _, when := range []string{"before reply", "after reply", "restart before reply", "change leaves before reply"} {
		t.Run(when, func(t *testing.T) {
			agent, owner := splitDrives(t)
			wait := make(chan struct{})
			line := &folderReply{Drive: agent, wait: wait}
			s := &splitRig{owner: owner, agent: agent, wire: &splitWire{Drive: line}}
			s.rig = &rig{t: t, name: "ada", dir: t.TempDir(), drive: &flaky{name: "ada", Drive: s.wire}}
			_, err := owner.SetRules(bg, api.Rules{Rules: []api.Rule{{
				ID: "own", What: []api.Act{api.ActCreate}, Where: []string{"box/sub/a", "new/sub/a"}, Effect: api.RuleHold,
			}}})
			s.do(err)
			s.open()
			t.Cleanup(func() { s.fs.Close() })
			func() {
				s.fs.order.Lock()
				defer s.fs.order.Unlock()
				s.atOnce(s.mkdir("box"), s.mkdir("box/sub"), s.save("box/sub/a", "A"),
					s.save("box/sub/b", "B"), s.save("box/c", "C"), s.save("other", "D"))
			}()
			s.waitFor("folder request", func() bool { return s.holds()["box/sub/a"] != "" })
			s.refuse(s.holds()["box/sub/a"])
			if s.requests() != 1 {
				t.Fatalf("expected one batch: %s", s.wire.sent())
			}
			if when == "after reply" {
				close(wait)
				s.settle()
				s.check("original refusal", s.held("box/sub/a"), saidNo)
			}
			if when == "restart before reply" {
				// The first rename already releases the root.
				s.do(s.move("box", "temp"))
				s.do(s.move("temp", "new"))
			} else {
				s.do(s.move("box", "new"))
			}
			change := func() {
				s.do(s.move("new/c", "new/moved"))
				s.do(s.save("new/sub/b", "edit"))
			}
			early := when == "change leaves before reply"
			if early {
				change()
			}
			if when == "restart before reply" {
				s.reopen()
			}
			if when != "after reply" {
				close(wait)
			}
			if !early {
				s.settle()
				s.check("no new request", s.asked(), "")
				equal(t, "only root and independent save", s.drive(), map[string]string{"new/": "", "other": "D"})
				for _, path := range []string{"new/sub", "new/sub/a", "new/sub/b", "new/c"} {
					s.check(path, s.held(path), saidNo)
				}
				s.reopen()
				change()
			}
			if left := s.settle(); left != 1 || s.held("new/sub/a") != saidNo || s.asked() != "" {
				t.Fatalf("only untouched a should stay refused: %+v", s.fs.Status())
			}
			want := map[string]string{"new/": "", "new/sub/": "", "new/sub/b": "edit", "new/moved": "C", "other": "D"}
			equal(t, "explicit changes", s.drive(), want)
			want["new/sub/a"] = "A"
			equal(t, "local", s.tree(), want)
			s.reopen()
			s.do(s.save("new/sub/a", "A"))
			s.settle()
			s.check("same bytes saved again", s.asked(), "new/sub/a")
		})
	}
}
