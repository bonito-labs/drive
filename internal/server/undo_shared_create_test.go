package server

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
)

func TestSharedUndoOverHTTP(t *testing.T) {
	ctx := t.Context()
	open := whole(t)
	d := open(t, owner)
	reader := owner
	reader.ReadOnly, reader.Actor.Kind = true, api.AgentToken
	readOnly := open(t, reader)
	create := func() api.Entry {
		r, err := d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: "x", Content: &api.Content{}}}})
		if err != nil {
			t.Fatal(err)
		}
		return r.Results[0].Entry
	}
	file := create()
	sel := history.Selection{Seqs: []int64{file.Rev}}
	preview := func() string {
		r, err := history.Undo(ctx, d, sel, history.Options{DryRun: true, Review: new(string)})
		if err != nil || len(r.Done) != 1 {
			t.Fatal(r, err)
		}
		return r.Review
	}
	old := preview()
	if create() != file {
		t.Fatal("a repeat changed the file")
	}
	for _, tc := range []struct {
		d    api.Drive
		opt  api.HistoryOptions
		want bool
	}{
		{d, api.HistoryOptions{ID: file.ID}, false},
		{d, api.HistoryOptions{ForUndo: true}, false},
		{readOnly, api.HistoryOptions{ID: file.ID, ForUndo: true}, false},
		{d, api.HistoryOptions{ID: file.ID, ForUndo: true}, true},
	} {
		page, err := tc.d.History(ctx, tc.opt)
		if err != nil || len(page.Changes) != 1 || page.Changes[0].SharedCreate != tc.want {
			t.Fatal(tc.opt, tc.want, page, err)
		}
	}
	if _, err := history.Undo(ctx, d, sel, history.Options{Review: &old}); api.CodeOf(err) != api.CodeStale {
		t.Fatal("old review", err)
	}
	fresh := preview()
	if r, err := history.Undo(ctx, d, sel, history.Options{Review: &fresh}); err != nil || len(r.Commits) != 1 {
		t.Fatal(r, err)
	}
}
