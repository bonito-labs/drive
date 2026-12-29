package cli

import (
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
)

// The session's own undo of one folder is part of its next selection.
func TestScriptRepeatsAScopedSessionUndo(t *testing.T) {
	r := newRig(t)
	if _, err := r.drive.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Session: "s-1",
		Ops: []api.Op{{Kind: api.OpMkdir, Path: "a/new"}, {Kind: api.OpMkdir, Path: "b/new"}}}); err != nil {
		t.Fatal(err)
	}
	there := func(path string) bool {
		_, err := r.seed.Stat(t.Context(), path)
		return err == nil
	}
	undo := func(folder string) (int, string) {
		status, _, msg := r.cli("", "undo", "--session", "s-1", "--in", folder, "--yes")
		return status, msg
	}
	takeBack := func() {
		info, err := r.seed.Info(t.Context())
		if err == nil {
			_, err = history.Undo(t.Context(), r.seed, history.Selection{Seqs: []int64{info.Seq}}, history.Options{})
		}
		if err != nil {
			t.Fatal(err)
		}
	}

	if status, msg := undo("a"); status != 0 || there("a/new") || !there("b/new") {
		t.Fatal("a", status, msg)
	}
	takeBack()
	if status, msg := undo("b"); status != 0 || !there("a/new") || there("b/new") {
		t.Fatal("b is independent", status, msg)
	}
	takeBack()
	if status, msg := undo("b"); status != ExitConflict || !strings.Contains(msg, "brought back") || !there("b/new") {
		t.Fatal("blind repeat", status, msg)
	}
}
