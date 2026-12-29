package mcp

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

type interruptedUndo struct {
	api.Drive
	attempts int
	after    func()
}

func (d *interruptedUndo) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	d.attempts++
	if d.attempts == 2 && d.after == nil {
		return api.CommitResult{}, api.Errorf(api.CodeUnauthorized, "Reconnect to the drive.")
	}
	result, err := d.Drive.Commit(ctx, req)
	if d.attempts == 1 && d.after != nil && err == nil {
		d.after()
	}
	return result, err
}

func twoBatchUndo(t *testing.T) (api.Drive, *interruptedUndo, []int64) {
	t.Helper()
	mem := apitest.NewMem("test")
	owner := mem.Open(ada)
	draft := put(t, owner, "draft.md", "draft")
	move := api.Op{Kind: api.OpMove, ID: draft.ID, Base: draft.Rev, To: "z.md"}
	var ops []api.Op
	for i := range api.MaxOps {
		ops = append(ops, api.Op{Kind: api.OpMkdir, Path: fmt.Sprintf("part-%04d", i)})
	}
	var seqs []int64
	for _, batch := range [][]api.Op{{move}, ops} {
		result, err := owner.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: batch})
		if err != nil {
			t.Fatal(err)
		}
		seqs = append(seqs, result.Seq)
	}
	return owner, &interruptedUndo{Drive: mem.Open(bot)}, seqs
}

func TestUndoStopsAfterPartialProgress(t *testing.T) {
	owner, interrupted, seqs := twoBatchUndo(t)
	agent := connect(t, interrupted)
	got, ok := agent.call("undo", in{"seqs": seqs, "apply": true})
	if ok || interrupted.attempts != 2 {
		t.Fatalf("attempts %d, success %t, reply %.180s", interrupted.attempts, ok, got)
	}
	for _, part := range []string{fmt.Sprintf("%d changes", api.MaxOps), "commit 4", "bonito connect"} {
		if !strings.Contains(got, part) {
			t.Fatalf("missing %q in %.200s", part, got)
		}
	}
	want(t, content(t, owner, "z.md"), "draft")
	fresh := previewArgs(t, agent.ok("undo", in{"seqs": seqs}, "draft.md"))
	agent.ok("undo", fresh, "Undone, 1 change")
	want(t, interrupted.attempts, 3)
	want(t, content(t, owner, "draft.md"), "draft")
}

func TestUndoReportsStaleSecondBatch(t *testing.T) {
	owner, interrupted, seqs := twoBatchUndo(t)
	interrupted.after = func() { put(t, owner, "z.md", "changed") }
	agent := connect(t, interrupted)
	follow := previewArgs(t, agent.ok("undo", in{"seqs": seqs}))
	agent.refused("undo", follow, fmt.Sprintf("%d changes", api.MaxOps), "commit 4", "Review it again")
	want(t, interrupted.attempts, 1)
	want(t, content(t, owner, "z.md"), "changed")
	want(t, content(t, owner, "draft.md"), "(not_found)")
}

func TestUndoNamesWhatIsOnlyPartlyUndone(t *testing.T) {
	d, a := pair(t)
	a.ok("write", in{"path": "a.md", "content": "one\n2\n3\n4\nfive\n"})
	a.ok("edit", in{"path": "a.md", "old_text": "one\n", "new_text": "ONE\n"})
	a.ok("edit", in{"path": "a.md", "old_text": "five", "new_text": "FIVE"})
	seqs := previewArgs(t, a.ok("undo", in{"session": "me"}))["seqs"].([]any)
	put(t, d, "a.md", "ONE\n2\n3\n4\nFIVE and more\n")
	follow := previewArgs(t, a.ok("undo", in{"seqs": seqs[1:]}, "Only partly undone", "line 5", "Part of the change is taken out"))
	a.ok("undo", follow, "The undo is partial", "Only partly undone", "line 5 stays", "Part of the change was taken out")
	want(t, content(t, d, "a.md"), "one\n2\n3\n4\nFIVE and more\n")
}
