package mcp

import (
	"fmt"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
)

func TestUndoRepeatByAgent(t *testing.T) {
	d, a := pair(t)
	a.ok("write", in{"path": "report.txt", "content": "original"})
	direct := in{"seqs": []int64{1}, "apply": true}
	a.ok("undo", direct, "Undone, 1 change")
	back, err := history.Undo(t.Context(), d, history.Selection{Seqs: []int64{2}}, history.Options{})
	if err != nil || len(back.Commits) != 1 {
		t.Fatal(back, err)
	}
	a.refused("undo", direct, "Commit 3 brought back")
	want(t, content(t, d, "report.txt"), "original")
	plan := previewArgs(t, a.ok("undo", in{"seqs": []int64{1}}, "earlier undo"))
	a.ok("undo", plan, "Undone, 1 change")
	want(t, content(t, d, "report.txt"), "(not_found)")
}

func TestUndoPreviewExplainsOmittedSharedFile(t *testing.T) {
	d, a := pair(t)
	var ops []api.Op
	for i := range 51 {
		ops = append(ops, api.Op{Kind: api.OpPut, Path: fmt.Sprintf("f%02d", i), Content: &api.Content{}})
	}
	save := func(ops []api.Op) {
		t.Helper()
		if _, err := d.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: ops}); err != nil {
			t.Fatal(err)
		}
	}
	save(ops)
	query := in{"seqs": []int64{1}}
	old := previewArgs(t, a.ok("undo", query, "and 1 more"))
	save(ops[50:])
	a.refused("undo", old, "Review it again")
	got := a.ok("undo", query, "and 1 more")
	if !strings.Contains(got, "Another save") || !strings.Contains(got, "trash") {
		t.Error("the shortened preview hides the other save")
	}
	want(t, content(t, d, "f50"), "")
	a.refused("undo", previewArgs(t, got), "needs a person's approval")
	want(t, content(t, d, "f50"), "")
}

func TestUndoReportsSharedFileAfterConfirmation(t *testing.T) {
	d, a := pair(t)
	for range 2 {
		op := api.Op{Kind: api.OpPut, Path: "file", Content: &api.Content{}}
		if _, err := d.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{op}}); err != nil {
			t.Fatal(err)
		}
	}
	plan := previewArgs(t, a.ok("undo", in{"seqs": []int64{1}}, "It goes to the trash for everyone."))
	a.ok("undo", plan, "It went to the trash for everyone.")
	want(t, content(t, d, "file"), "(not_found)")
}
