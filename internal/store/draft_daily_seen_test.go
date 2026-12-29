package store

import (
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestDailyAcceptDeletesOnlyWhatWasSeen(t *testing.T) {
	t.Parallel()
	type drafted struct {
		on    api.Drive
		write func(p string)
		move  func(from, to string)
		mkdir func(p string)
		drop  func(p string)
	}
	for _, c := range []struct {
		name  string
		work  func(d drafted)
		after func(d drafted)
		only  string // where the one picked was in the review
		stale bool
	}{
		{"moved into a new folder that went", func(d drafted) {
			d.mkdir("keep")
			d.move("old/plan.md", "keep/plan.md")
		}, func(d drafted) { d.drop("keep") }, "", true},
		{"picked, moved into a new folder that went", func(d drafted) {
			d.mkdir("keep")
			d.move("old/plan.md", "keep/plan.md")
		}, func(d drafted) { d.drop("keep") }, "keep/plan.md", true},
		{"moved out of a deleted folder, then deleted", func(d drafted) {
			d.move("old/plan.md", "plan.md")
			d.drop("old")
		}, func(d drafted) { d.drop("plan.md") }, "", true},
		{"picked folder, what was moved out of it then deleted", func(d drafted) {
			d.move("old/plan.md", "plan.md")
			d.drop("old")
		}, func(d drafted) { d.drop("plan.md") }, "old", true},
		{"moved out of a deleted folder into one that went", func(d drafted) {
			d.mkdir("keep")
			d.move("old/plan.md", "keep/plan.md")
			d.drop("old")
		}, func(d drafted) { d.drop("keep") }, "", true},
		{"control: a delete that was seen", func(d drafted) {
			d.drop("old/plan.md")
		}, func(drafted) {}, "", false},
		{"control: a folder that was seen to go, and other work since", func(d drafted) {
			d.drop("old")
		}, func(d drafted) { d.write("later.md") }, "old", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s, a, d := owned(t, t.TempDir(), time.Now)
			defer s.Close()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			save(t, d, "old/plan.md", 0, send(t, d, []byte("plan\n")))
			initial, err := d.Stat(bg, "old/plan.md")
			must(err)
			before, err := apitest.ReadAll(bg, d, initial.ID, 0)
			must(err)
			if initial.ID == "" || string(before) != "plan\n" {
				t.Fatal("missing original plan")
			}
			info, err := d.Info(bg)
			must(err)
			draft, err := a.CreateDraft(bg, info.ID, api.DraftRequest{Name: "tidy"})
			must(err)
			on, err := a.Open(bg, draft.ID)
			must(err)
			do := func(op api.Op) {
				t.Helper()
				_, err := on.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{op}})
				must(err)
			}
			work := drafted{on: on,
				write: func(p string) { t.Helper(); save(t, on, p, 0, send(t, on, []byte(p))) },
				mkdir: func(p string) { t.Helper(); do(api.Op{Kind: api.OpMkdir, Path: p}) },
				move: func(from, to string) {
					t.Helper()
					e, err := on.Stat(bg, from)
					must(err)
					do(api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: to})
				},
				drop: func(p string) {
					t.Helper()
					e, err := on.Stat(bg, p)
					must(err)
					if e.Kind == api.Folder {
						now, err := on.Info(bg)
						must(err)
						e.Rev = now.Seq
					}
					do(api.Op{Kind: api.OpDelete, ID: e.ID, Base: e.Rev})
				}}
			c.work(work)
			seen, err := a.UpdateDraft(bg, draft.ID)
			must(err)
			req := api.AcceptRequest{Key: api.NewKey(), Seq: seen.Seq, Base: seen.Base}
			for _, change := range seen.Changed {
				if change.Entry.Path == c.only {
					req.Only = []string{change.Entry.ID}
				}
			}
			if (c.only != "") != (len(req.Only) == 1) {
				t.Fatalf("%q is not in the review: %+v", c.only, seen.Changed)
			}
			c.after(work)
			save(t, d, "unrelated.md", 0, send(t, d, []byte("u\n")))

			done, err := a.AcceptDraft(bg, draft.ID, req)
			observed, gone := d.Stat(bg, "old/plan.md")
			if !c.stale {
				must(err)
				if done.Accepted != 1 || api.CodeOf(gone) != api.CodeNotFound {
					t.Fatalf("accepted %+v, plan.md: %v", done, gone)
				}
				return
			}
			if gone != nil {
				t.Errorf("old/plan.md is off the drive, and the review said it is kept: %v", gone)
			}
			if err == nil || api.CodeOf(err) != api.CodeStale {
				t.Fatalf("accepted %+v, %v, want stale", done, err)
			}
			if observed.ID != initial.ID || observed.Rev != initial.Rev {
				t.Fatal("the original entry or version was replaced")
			}
			current, err := apitest.ReadAll(bg, d, observed.ID, 0)
			must(err)
			if string(current) != string(before) {
				t.Fatal("the original plan was edited")
			}
			t.Log("verified original path, ID, revision and bytes")
			again, err := a.UpdateDraft(bg, draft.ID)
			must(err)
			listed := false
			for _, c := range again.Changed {
				if c.Kind == api.OpDelete && (c.Entry.ID == initial.ID || c.Entry.ID == initial.Parent) {
					listed = true
				}
			}
			if !listed {
				t.Fatal("fresh review did not show removal of the file or its folder")
			}
			fresh, err := a.AcceptDraft(bg, draft.ID, api.AcceptRequest{Key: api.NewKey(), Seq: again.Seq, Base: again.Base})
			if err != nil {
				t.Fatalf("after a second look: %v", err)
			}
			if fresh.Accepted < 1 || fresh.Seq == 0 {
				t.Fatal("the fresh decision did not commit")
			}
			if _, err := d.Stat(bg, "old/plan.md"); api.CodeOf(err) != api.CodeNotFound {
				t.Fatalf("after a second look: %v", err)
			}
			if _, err := d.StatID(bg, initial.ID); api.CodeOf(err) != api.CodeNotFound {
				t.Fatalf("original plan is still live after fresh acceptance: %v", err)
			}
			t.Log("verified fresh review, acceptance, and removal of the path and original ID")
		})
	}
}
