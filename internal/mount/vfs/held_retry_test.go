package vfs

import (
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/fsys"
)

func TestResaveAfterLongHold(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		create, pending, empty bool
	}{
		{name: "refused edit"},
		{name: "refused create", create: true},
		{name: "pending edit", pending: true},
		{name: "pending create", create: true, pending: true},
		{name: "deliberate truncate", empty: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const path = "notes.txt"
				owner, agent, _ := heldEditDrive(t, "memory")
				r := &rig{t: t, name: "ada", dir: t.TempDir(), drive: &flaky{name: "ada", Drive: agent}}
				if !tc.create {
					_, err := owner.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
						{Kind: api.OpPut, Path: path, Content: &api.Content{Size: 4, Inline: []byte("seed")}},
					}})
					r.do(err)
				}
				_, err := owner.SetRules(bg, api.Rules{Rules: []api.Rule{{ID: "own", What: []api.Act{api.ActCreate, api.ActEdit}, Effect: api.RuleHold}}})
				r.do(err)
				r.open()
				defer r.fs.Close()
				r.do(r.save(path, "B"))
				r.waitFor("held save", func() bool { return r.held(path) != "" })
				first := r.held(path)
				if !tc.pending {
					_, err = apitest.Settle(bg, owner, first, false)
					r.do(err)
					r.fs.checkHeld(bg)
					r.waitFor("refusal", func() bool { return r.held(path) == saidNo })
				}
				time.Sleep(maxOpen + time.Second)

				// A new save starts with a truncate. Until it settles, the
				// owner should see only the original request, if still pending.
				ino, err := r.walk(path)
				r.do(err)
				zero := int64(0)
				_, err = r.fs.Setattr(bg, ino, fsys.SetAttr{Size: &zero})
				r.do(err)
				time.Sleep(quietBlank / 2)
				synctest.Wait()
				holds, err := owner.Holds(bg)
				r.do(err)
				if tc.pending {
					if len(holds) != 1 || holds[0].ID != first {
						t.Error("pending request changed during truncate")
					}
				} else if len(holds) != 0 {
					t.Error("asked again during truncate")
				}
				want := ""
				if !tc.empty {
					want = "next"
					r.do(r.fs.Write(bg, ino, []byte(want), 0))
					r.do(r.fs.Sync(bg, ino))
				}
				var replacement string
				r.waitFor("replacement", func() bool {
					replacement = r.held(path)
					return replacement != "" && replacement != first
				})
				// The mount records the replacement before the drive
				// finishes withdrawing the original request.
				r.waitFor("withdrawal of the original request", func() bool {
					holds, err = owner.Holds(bg)
					r.do(err)
					return !slices.ContainsFunc(holds, func(h api.Hold) bool { return h.ID == first })
				})
				if len(holds) != 1 || holds[0].ID != replacement {
					t.Fatalf("pending saves %v, want only %s", holds, replacement)
				}
				_, err = apitest.Settle(bg, owner, holds[0].ID, true)
				r.do(err)
				e, err := owner.Stat(bg, path)
				r.do(err)
				_, data, err := api.ReadFile(bg, owner, e.ID, 0, 1024)
				r.do(err)
				if string(data) != want {
					t.Fatalf("approved %q, want %q", data, want)
				}
			})
		})
	}
}
