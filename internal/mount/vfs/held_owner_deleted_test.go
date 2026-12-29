package vfs

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// The owner deletes a file, or its folder, while an edit of it waits for a
// person. The writer keeps the bytes and does not put them back by itself.
func TestOwnerDeleteKeepsHeldEditHere(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mode    string // of heldPut
		parent  bool   // the folder is deleted
		offline bool   // the writer hears of it all after a restart
		first   string // a decision before the delete: "approve" or "refuse"
		after   string // and one after it
		later   bool   // the writer saves again before it hears of the delete
		again   bool   // the writer saves again after it heard of the delete
		live    string // on the drive in the end, "" when it is deleted
		here    string // on the mount, "" when it is gone
		holds   int
	}{
		{name: "waiting", here: "B", holds: 1},
		{name: "waiting, offline", offline: true, here: "B", holds: 1},
		{name: "waiting, late answer", mode: "late", here: "B", holds: 1},
		{name: "waiting, lost answer", mode: "lost", here: "B", holds: 1},
		{name: "lost then approved then deleted", mode: "lost", offline: true, first: "approve", here: "B"},
		{name: "lost then refused then deleted", mode: "lost", offline: true, first: "refuse", here: "B"},
		{name: "approved after", after: "approve", live: "B", here: "B"},
		{name: "approved after, offline", offline: true, after: "approve", live: "B", here: "B"},
		{name: "refused after", after: "refuse", here: "B"},
		{name: "refused after, offline", offline: true, after: "refuse", here: "B"},
		{name: "approved before", first: "approve", here: ""},
		{name: "approved before, offline", offline: true, first: "approve", here: "B"},
		{name: "refused before", first: "refuse", here: "B"},
		{name: "refused before, offline", offline: true, first: "refuse", here: "B"},
		{name: "later unsent save", offline: true, later: true, here: "C", holds: 1},
		{name: "later unsent save, refused", offline: true, later: true, after: "refuse", here: "C"},
		{name: "saved again", again: true, live: "C", here: "C", holds: 1},
		{name: "folder, waiting", parent: true, here: "B", holds: 1},
		{name: "folder, waiting, offline", parent: true, offline: true, here: "B", holds: 1},
		{name: "folder, approved after", parent: true, after: "approve", live: "B", here: "B"},
		{name: "folder, refused after", parent: true, after: "refuse", here: "B"},
		{name: "folder, approved before, offline", parent: true, offline: true, first: "approve", here: "B"},
	} {
		for _, backend := range []string{"HTTP", "memory"} {
			t.Run(tc.name+"/"+backend, func(t *testing.T) {
				must := func(err error) {
					t.Helper()
					if err != nil {
						t.Fatal(err)
					}
				}
				path := "notes.txt"
				if tc.parent {
					path = "docs/notes.txt"
				}
				owner, agent, _ := heldEditDrive(t, backend)
				var ops []api.Op
				if tc.parent {
					ops = append(ops, api.Op{Kind: api.OpMkdir, Path: "docs"})
				}
				ops = append(ops, api.Op{Kind: api.OpPut, Path: path, Content: &api.Content{Size: 4, Inline: []byte("seed")}})
				made, err := owner.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: ops})
				must(err)
				_, err = owner.SetRules(bg, api.Rules{Rules: []api.Rule{{ID: "own", What: []api.Act{api.ActEdit}, Effect: api.RuleHold}}})
				must(err)

				d := &heldPut{Drive: agent, mode: tc.mode, text: "B", release: make(chan struct{})}
				r := &rig{t: t, name: "ada", dir: t.TempDir(), drive: &flaky{name: "ada", Drive: d}}
				r.open()
				t.Cleanup(func() { r.fs.Close() })
				holds := func() []api.Hold {
					t.Helper()
					list, err := owner.Holds(bg)
					must(err)
					return list
				}
				settle := func() {
					t.Helper()
					r.waitFor("the drive", r.fs.current.Load)
					for range 2 {
						must(r.fs.catchUp(bg))
						r.fs.checkHeld(bg)
						ctx, cancel := context.WithTimeout(bg, 5*time.Second)
						r.fs.Flush(ctx)
						must(ctx.Err())
						cancel()
					}
					must(r.fs.catchUp(bg))
				}
				drive := func() map[string]string {
					t.Helper()
					page, err := owner.List(bg, api.ListOptions{Recursive: true})
					must(err)
					files := map[string]string{}
					for _, e := range page.Entries {
						if e.Kind == api.Folder {
							continue
						}
						_, data, err := api.ReadFile(bg, owner, e.ID, e.Rev, 1024)
						must(err)
						files[e.Path] = string(data)
					}
					return files
				}
				offline := func() {
					d.offline(true)
					must(r.fs.Close())
				}
				reconnect := func() {
					d.offline(false)
					r.open()
				}

				must(r.save(path, "B"))
				r.waitFor("request for a person", func() bool { return len(holds()) == 1 && (tc.mode != "" || r.held(path) != "") })
				edit := holds()[0].ID
				if tc.mode != "" {
					r.waitFor("the edit to be sent", func() bool { return d.sent() != nil })
				}
				switch {
				case tc.mode == "lost":
					must(r.fs.Close())
				case tc.offline:
					offline()
				}
				if tc.later {
					r.open()
					must(r.save(path, "C"))
					must(r.fs.Close())
				}
				decide := func(how string) {
					t.Helper()
					if how != "" {
						_, err := apitest.Settle(bg, owner, edit, how == "approve")
						must(err)
					}
				}
				decide(tc.first)
				if tc.first != "" && !tc.offline {
					settle()
				}
				gone := made.Results[0].Entry
				now, err := owner.List(bg, api.ListOptions{Recursive: true})
				must(err)
				for _, e := range now.Entries {
					if e.ID == gone.ID {
						gone = e
					}
				}
				info, err := owner.Info(bg)
				must(err)
				base := gone.Rev
				if tc.parent {
					base = info.Seq
				}
				_, err = owner.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpDelete, ID: gone.ID, Base: base}}})
				must(err)
				if tc.mode == "late" {
					close(d.release)
				}
				if tc.offline || tc.mode == "lost" {
					reconnect()
				}
				settle()
				if tc.again {
					must(r.save(path, "C"))
					settle()
				}
				decide(tc.after)
				for _, when := range []string{"now", "after a restart"} {
					settle()
					want, here := map[string]string{}, map[string]string{}
					if tc.live != "" {
						want[path] = tc.live
					}
					if tc.here != "" {
						here[path] = tc.here
					}
					got, local := drive(), r.tree()
					t.Logf("%s: drive %q, here %q, %d holds, unsent %d", when, got, local, len(holds()), r.fs.Status().Unsent)
					if !maps.Equal(got, want) {
						t.Errorf("%s the drive has %q, want %q", when, got, want)
					}
					if tc.parent {
						delete(local, "docs")
						delete(local, "docs/")
					}
					if !maps.Equal(local, here) {
						t.Errorf("%s the mount has %q, want %q", when, local, here)
					}
					if n := len(holds()); n != tc.holds {
						t.Errorf("%s: %d approvals, want %d", when, n, tc.holds)
					}
					if tc.first == "approve" && tc.offline {
						if p := r.fs.Status().Problems; len(p) != 1 || p[0].Message != deletedWords {
							t.Errorf("%s: a deletion after approval should be explained, got %+v", when, p)
						}
					}
					// An independent save goes on as usual.
					must(r.save("other-"+when[:3]+".txt", "mine"))
					settle()
					if got := drive()["other-"+when[:3]+".txt"]; got != "mine" {
						t.Errorf("%s: an independent save is %q on the drive", when, got)
					}
					must(r.remove("other-" + when[:3] + ".txt"))
					settle()
					must(r.fs.Close())
					r.open()
				}
			})
		}
	}
}

// Without anything waiting, an unsent edit still wins over a delete.
func TestOwnerDeleteOfUnheldEdit(t *testing.T) {
	for _, backend := range []string{"HTTP", "memory"} {
		t.Run(backend, func(t *testing.T) {
			owner, agent, _ := heldEditDrive(t, backend)
			made, err := owner.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: "notes.txt", Content: &api.Content{Size: 4, Inline: []byte("seed")}}}})
			if err != nil {
				t.Fatal(err)
			}
			d := &heldPut{Drive: agent}
			r := &rig{t: t, name: "ada", dir: t.TempDir(), drive: &flaky{name: "ada", Drive: d}}
			r.open()
			t.Cleanup(func() { r.fs.Close() })
			r.waitFor("the drive", r.fs.current.Load)
			d.offline(true)
			r.do(r.save("notes.txt", "B"))
			ctx, cancel := context.WithTimeout(bg, time.Second)
			defer cancel()
			r.fs.Flush(ctx) // tried to send, and nothing arrived
			r.do(r.fs.Close())
			e := made.Results[0].Entry
			if _, err := owner.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpDelete, ID: e.ID, Base: e.Rev}}}); err != nil {
				t.Fatal(err)
			}
			d.offline(false)
			r.open()
			r.waitFor("the edit back on the drive", func() bool {
				page, err := owner.List(bg, api.ListOptions{})
				return err == nil && len(page.Entries) == 1 && page.Entries[0].ID == e.ID && page.Entries[0].Size == 1
			})
		})
	}
}
