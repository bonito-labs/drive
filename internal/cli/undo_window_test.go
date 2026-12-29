package cli

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func TestUndoAfterAnUnrelatedSaveLeavesTheWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		ctx := t.Context()
		if status, _, msg := r.cli("", "mkdir", "reports"); status != 0 {
			t.Fatal(status, msg)
		}
		r.write("outside.md", "old")
		time.Sleep(90 * time.Minute)
		file := r.write("reports/a.md", "keep")
		script := []string{"undo", "--by", "Ann", "--since", "2h", "--in", "reports", "--yes"}
		if status, _, msg := r.cli("", script...); status != 0 {
			t.Fatal(status, msg)
		}
		back, err := r.seed.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpRestore, ID: file.ID, Base: 4}}})
		if err != nil {
			t.Fatal(err)
		}

		// Only outside.md ages out. The undo inside reports is the same.
		time.Sleep(time.Hour)
		if status, out, msg := r.cli("", script...); status != ExitConflict || !strings.Contains(strings.ToLower(msg), "commit 5 brought back") {
			t.Errorf("repeat returned %d, stdout %q, stderr %q", status, out, msg)
		}
		if info, err := r.seed.Info(ctx); err != nil || info.Seq != back.Seq {
			t.Errorf("head %d, want %d: %v", info.Seq, back.Seq, err)
		}
		if e, err := r.seed.Stat(ctx, file.Path); err != nil || e.ID != file.ID || r.read(file.Path) != "keep" {
			t.Errorf("restored report changed: %v %v", e, err)
		}
	})
}
