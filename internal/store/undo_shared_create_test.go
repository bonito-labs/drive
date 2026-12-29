package store

import (
	"context"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
)

type beforeUndoCommit struct {
	api.Drive
	before func()
}

func (d *beforeUndoCommit) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	if d.before != nil {
		d.before()
		d.before = nil
	}
	return d.Drive.Commit(ctx, req)
}

func TestUndoSharedCreate(t *testing.T) {
	for _, path := range []string{"x", "folder/x"} {
		t.Run(path, func(t *testing.T) {
			s, a, d := owned(t, t.TempDir(), nil)
			defer s.Close()
			setRules(t, d, api.Rule{ID: "own", What: []api.Act{api.ActCreate}, Effect: api.RuleHold})
			_, one := agent(t, a, d, "", 0)
			_, two := agent(t, a, d, "", 0)
			_, first := putAside(t, one, put(path, text("same")))
			_, second := putAside(t, two, put(path, text("same")))
			settle(t, d, first, api.HoldResult{Applied: 1})
			file, err := d.Stat(bg, path)
			must(t, err)
			sel := history.Selection{Seqs: []int64{file.Rev}}
			preview := func() history.Result {
				r, err := history.Undo(bg, d, sel, history.Options{DryRun: true, Review: new(string)})
				if err != nil || r.Review == "" || len(r.Done) == 0 {
					t.Fatal(r, err)
				}
				return r
			}
			old := preview()
			approve := func() { settle(t, d, second, api.HoldResult{Applied: 1}) }
			var drive api.Drive = d
			if path == "x" {
				approve()
			} else {
				// Approve after the final review check, just before the folder delete.
				drive = &beforeUndoCommit{d, approve}
			}
			r, err := history.Undo(bg, drive, sel, history.Options{Review: &old.Review, Deletes: api.GuardMeant})
			if api.CodeOf(err) != api.CodeStale || len(r.Commits)+len(r.Done) != 0 {
				t.Fatalf("old review: %+v, %v", r, err)
			}
			if e, err := d.Stat(bg, path); err != nil || e != file {
				t.Fatal(e, err)
			}
			if info, err := d.Info(bg); err != nil || info.Seq != file.Rev {
				t.Fatal(info, err)
			}
			if trash, err := d.List(bg, api.ListOptions{Deleted: true}); err != nil || len(trash.Entries) != 0 {
				t.Fatal(trash, err)
			}
			fresh := preview()
			last := fresh.Done[len(fresh.Done)-1]
			if fresh.Review == old.Review || last.ID != file.ID || !strings.Contains(last.Text, "Another save") {
				t.Fatal(fresh)
			}
			// A legacy Undo sends only ID and base. An ordinary --yes has no review either.
			target, err := d.Stat(bg, strings.Split(path, "/")[0])
			must(t, err)
			_, err = d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Undoes: sel.Seqs, Deletes: api.GuardMeant,
				Ops: []api.Op{{Kind: api.OpDelete, ID: target.ID, Base: target.Rev}}})
			if api.CodeOf(err) != api.CodeStale {
				t.Fatal("unreviewed commit", err)
			}
			if _, err := history.Undo(bg, d, sel, history.Options{}); api.CodeOf(err) != api.CodeStale {
				t.Fatal("unreviewed undo", err)
			}
			if r, err = history.Undo(bg, d, sel, history.Options{Review: &fresh.Review, Deletes: api.GuardMeant}); err != nil || len(r.Commits) != 1 {
				t.Fatal(r, err)
			}
			if _, err := d.Stat(bg, path); api.CodeOf(err) != api.CodeNotFound {
				t.Fatal("confirmed undo did not remove the file", err)
			}
		})
	}
}

func TestUndoIgnoresUnrelatedSharedCreate(t *testing.T) {
	s, _, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	ordinary := apply(t, d, put("ordinary", text("first")))
	other := put("other", text("same"))
	keep := apply(t, d, other)
	sel := history.Selection{Seqs: []int64{ordinary.Rev}}
	plan, err := history.Undo(bg, d, sel, history.Options{DryRun: true, Review: new(string)})
	must(t, err)
	apply(t, d, other)
	checkSharedMarker(t, d, keep, true)
	if r, err := history.Undo(bg, d, sel, history.Options{Review: &plan.Review}); err != nil || len(r.Commits) != 1 {
		t.Fatal(r, err)
	}
	sel.Seqs[0] = apply(t, d, put("another", text("ok"))).Rev
	if r, err := history.Undo(bg, d, sel, history.Options{}); err != nil || len(r.Commits) != 1 {
		t.Fatal(r, err)
	}
	if e, err := d.Stat(bg, keep.Path); err != nil || e != keep {
		t.Fatal(e, err)
	}
}
