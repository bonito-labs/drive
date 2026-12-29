package history

import (
	"fmt"
	"slices"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestUndoReviewRejectsNewRestore(t *testing.T) {
	d := newDrive(t)
	d.write("report.md", "original")
	removed := d.as(robot).remove("report.md")
	created := d.as(robot).write("working.md", "draft")
	d.as(bob).write("report.md", "replacement")

	s := Selection{Session: robot.Session}
	preview, err := Undo(t.Context(), d, s, Options{DryRun: true, Review: new(string)})
	if err != nil || preview.Review == "" || !slices.Equal(preview.Seqs, []int64{removed, created}) ||
		steps(preview.Left) != "left report.md" || steps(preview.Done) != "deleted working.md" {
		t.Fatalf("preview: %+v, %v", preview, err)
	}
	again, err := Undo(t.Context(), d, s, Options{DryRun: true, Review: new(string)})
	if err != nil || again.Review != preview.Review {
		t.Fatalf("repeating the preview changed the review: %v", err)
	}

	last := d.as(bob).move("report.md", "final.md")
	s.Seqs = preview.Seqs
	result, err := Undo(t.Context(), d, s, Options{Review: &preview.Review})
	if api.CodeOf(err) != api.CodeStale || len(result.Commits) != 0 {
		t.Fatalf("restore became possible after review: commits %v, error %v", result.Commits, err)
	}
	if info, err := d.Info(t.Context()); err != nil || info.Seq != last {
		t.Fatalf("drive at %d, want %d: %v", info.Seq, last, err)
	}
	d.want("final.md \"replacement\"\nworking.md \"draft\"\n")
}

func TestUndoReviewPinsCommits(t *testing.T) {
	d := newDrive(t)
	first := d.as(robot).write("working.md", "draft")
	s := Selection{Session: robot.Session}
	plain, err := Undo(t.Context(), d, s, Options{DryRun: true})
	if err != nil || plain.Review != "" {
		t.Fatalf("preview without review: %+v, %v", plain, err)
	}
	preview, err := Undo(t.Context(), d, s, Options{DryRun: true, Review: new(string)})
	if err != nil || preview.Review == "" || !slices.Equal(preview.Seqs, []int64{first}) {
		t.Fatalf("preview: %+v, %v", preview, err)
	}
	if _, err := Undo(t.Context(), d, s, Options{Review: &preview.Review}); api.CodeOf(err) != api.CodeInvalid {
		t.Fatalf("review without explicit commits: %v", err)
	}
	s.Seqs = preview.Seqs
	if _, err := Undo(t.Context(), d, s, Options{Review: new(string)}); api.CodeOf(err) != api.CodeInvalid {
		t.Fatalf("empty review: %v", err)
	}
	d.want("working.md \"draft\"\n")

	d.as(bob).write("notes.md", "unrelated")
	d.as(robot).write("later.md", "new draft")
	result, err := Undo(t.Context(), d, s, Options{Review: &preview.Review})
	if err != nil || !slices.Equal(result.Seqs, []int64{first}) || steps(result.Done) != "deleted working.md" {
		t.Fatalf("applying reviewed commits: %+v, %v", result, err)
	}
	d.want("later.md \"new draft\"\nnotes.md \"unrelated\"\n")
}

func TestUndoReviewChecksRevisionsOnRetry(t *testing.T) {
	d := newDrive(t)
	d.write("draft.md", "draft")
	d.as(robot).move("draft.md", "report.md")
	s := Selection{Session: robot.Session}
	preview, err := Undo(t.Context(), d, s, Options{DryRun: true, Review: new(string)})
	if err != nil || steps(preview.Done) != "moved draft.md" {
		t.Fatalf("preview: %+v, %v", preview, err)
	}
	s.Seqs = preview.Seqs
	// The move still looks the same, but the file it would move has changed.
	race := &meanwhile{d.Drive, func() { d.as(bob).write("report.md", "finished") }}
	result, err := Undo(t.Context(), race, s, Options{Review: &preview.Review})
	if api.CodeOf(err) != api.CodeStale || len(result.Commits) != 0 {
		t.Fatalf("moved a changed file: %+v, %v", result, err)
	}
	d.want("report.md \"finished\"\n")
}

func TestUndoReviewLeavesRefusedFilesAlone(t *testing.T) {
	mem := apitest.NewMem("test")
	d := &drive{T: t, Drive: mem.Open(apitest.Grant{Actor: robot})}
	s := Selection{Seqs: []int64{d.write("notes.md", "keep")}}
	preview, err := Undo(t.Context(), d, s, Options{DryRun: true, Review: new(string)})
	if err != nil {
		t.Fatal(err)
	}
	readOnly := mem.Open(apitest.Grant{Actor: robot, ReadOnly: true})
	result, err := Undo(t.Context(), readOnly, s, Options{Review: &preview.Review})
	if err != nil || len(result.Commits) != 0 || len(result.Done) != 0 || steps(result.Left) != "left notes.md" {
		t.Fatalf("read only: %+v, %v", result, err)
	}
	d.want("notes.md \"keep\"\n")
}

func TestUndoReviewMergesLaterEdits(t *testing.T) {
	d := newDrive(t)
	d.write("a.md", lines(1, 9))
	d.as(robot).write("a.md", lines(1, 9, "2", "robot"))
	d.as(bob).write("a.md", lines(1, 9, "2", "robot", "8", "bob"))
	s := Selection{Session: robot.Session}
	preview, err := Undo(t.Context(), d, s, Options{DryRun: true, Review: new(string)})
	if err != nil || steps(preview.Done) != "merged a.md" {
		t.Fatalf("preview: %+v, %v", preview, err)
	}
	s.Seqs = preview.Seqs
	result, err := Undo(t.Context(), d, s, Options{Review: &preview.Review})
	if err != nil || !slices.Equal(result.Done, preview.Done) {
		t.Fatalf("merge: %+v, %v", result, err)
	}
	d.want(fmt.Sprintf("a.md %q\n", lines(1, 9, "8", "bob")))
}

func TestUndoReviewRejectsAChangedSecondBatch(t *testing.T) {
	d := newDrive(t)
	d.write("draft.md", "draft")
	agent := d.as(robot)
	agent.move("draft.md", "z.md")
	var ops []api.Op
	for i := range api.MaxOps {
		ops = append(ops, api.Op{Kind: api.OpPut, Path: fmt.Sprintf("f%04d", i), Content: &api.Content{Size: 1, Inline: []byte("x")}})
	}
	agent.commit(ops...)
	s := Selection{Session: robot.Session}
	preview, err := Undo(t.Context(), d, s, Options{DryRun: true, Review: new(string)})
	if err != nil || len(preview.Done) != api.MaxOps+1 {
		t.Fatalf("preview: %d steps, %v", len(preview.Done), err)
	}
	s.Seqs = preview.Seqs
	race := &meanwhile{d.Drive, func() { d.as(bob).write("z.md", "finished") }}
	result, err := Undo(t.Context(), race, s, Options{Review: &preview.Review, Deletes: api.GuardMeant})
	if api.CodeOf(err) != api.CodeStale || len(result.Commits) != 1 || len(result.Done) != api.MaxOps {
		t.Fatalf("commits %v, %d done, error %v", result.Commits, len(result.Done), err)
	}
	d.want("z.md \"finished\"\n")
}
