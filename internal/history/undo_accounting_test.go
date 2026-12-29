package history

import (
	"fmt"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestPartialUndoCountsOnlyCommittedFolderDeletes(t *testing.T) {
	d := newDrive(t)
	agent := d.as(robot)
	agent.write("a/notes/first.md", "first")
	// The delete of a and these files fill the first commit. Each folder
	// delete takes its descendants along without separate ops.
	var ops []api.Op
	for i := range api.MaxOps - 1 {
		ops = append(ops, api.Op{Kind: api.OpPut, Path: fmt.Sprintf("f%04d", i), Content: &api.Content{Size: 1, Inline: []byte("x")}})
	}
	agent.commit(ops...)
	agent.write("z/notes/last.md", "last")

	selection := Selection{Session: "s1"}
	options := Options{Deletes: api.GuardMeant}
	result, err := Undo(t.Context(), &failsAfter{d.Drive, 1}, selection, options)
	if api.CodeOf(err) != api.CodeUnavailable || len(result.Commits) != 1 {
		t.Fatalf("commits %v, error %v", result.Commits, err)
	}
	if _, err := d.Stat(t.Context(), "a/notes/first.md"); api.CodeOf(err) != api.CodeNotFound {
		t.Fatalf("first file should be gone: %v", err)
	}
	d.entry("z/notes/last.md")
	if len(result.Done) != api.MaxOps+2 || steps(result.Done[:3]) != "deleted a, deleted a/notes, deleted a/notes/first.md" {
		t.Errorf("reported %d deletions, want %d including the contents of a only", len(result.Done), api.MaxOps+2)
	}

	retry, err := Undo(t.Context(), d, selection, options)
	if err != nil || steps(retry.Done) != "deleted z, deleted z/notes, deleted z/notes/last.md" {
		t.Fatalf("retry: %s, %v", steps(retry.Done), err)
	}
}
