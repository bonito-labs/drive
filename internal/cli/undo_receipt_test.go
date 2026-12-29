package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/history"
)

func undoJSON(t *testing.T, r *rig, args ...string) string {
	t.Helper()
	status, out, msg := r.cli("", append([]string{"undo", "--dry-run", "--json"}, args...)...)
	var plan history.Result
	if err := json.Unmarshal([]byte(out), &plan); err != nil || status != 0 || msg != "" ||
		len(plan.Seqs) == 0 || plan.Commits == nil || len(plan.Commits) != 0 || plan.Done == nil || plan.Left == nil {
		t.Fatalf("preview: %d, %.400s, %q, %v", status, out, msg, err)
	}
	return out
}

func TestUndoApplyReviewPinsSelection(t *testing.T) {
	for _, flags := range [][]string{{"--session", "s9"}, {"--by", "codex", "--since", "1h"}} {
		t.Run(flags[0], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.write("reports/keep", "another writer")
				owner := r.drive
				r.agent()
				r.seed, r.drive = r.drive, owner
				fileIDRig{rig: r}.ops(previewPut("reports/first", "one"), previewPut("outside", "two"))
				preview := undoJSON(t, r, append(flags, "--in", "reports")...)

				time.Sleep(2 * time.Hour) // the reviewed save is now outside --since
				r.write("reports/later", "same session")
				r.seed = owner
				r.write("notes", "unrelated")
				status, out, msg := r.cli(preview, "undo", "--apply-review", "-", "--json")
				var got history.Result
				if err := json.Unmarshal([]byte(out), &got); err != nil || status != 0 || msg != "" ||
					!slices.Equal(got.Seqs, []int64{2}) || !slices.Equal(got.Commits, []int64{5}) ||
					len(got.Done) != 1 || got.Done[0].Path != "reports/first" || got.Scope == "" || got.Review != "" {
					t.Fatalf("apply: %d, %s, %q, %v", status, out, msg, err)
				}
				if _, err := owner.Stat(t.Context(), "reports/first"); api.CodeOf(err) != api.CodeNotFound ||
					r.read("outside") != "two" || r.read("reports/later") != "same session" || r.read("notes") != "unrelated" {
					t.Fatalf("wrong files after undo: %v", err)
				}
			})
		})
	}
}

func TestUndoApplyReviewPinsDrive(t *testing.T) {
	d, other := newDesk(t), newDesk(t)
	d.at("team", "notes/a", "one")
	d.at("team", "notes/a", "two")
	other.at("team", "notes/a", "other")
	other.at("team", "notes/a", "keep")
	preview := d.ok("undo", "2", "--in", "team:notes", "--dry-run", "--json")
	file := filepath.Join(t.TempDir(), "undo.json")
	if err := os.WriteFile(file, []byte(preview.out), 0o600); err != nil {
		t.Fatal(err)
	}

	d.ok("drive", "rename", "team", "old")
	saved, err := config.Load(other.getenv)
	if err != nil {
		t.Fatal(err)
	}
	server := saved.Servers[0]
	server.Name = "other"
	if err := config.Update(d.getenv, func(c *config.Config) error {
		c.Set(server)
		c.Default = "other/team"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d.vars["BONITO_DRIVE"] = "other/team"
	d.ok("undo", "--apply-review", file, "--json")
	d.reads("local/old", "notes/a", "one")
	other.reads("team", "notes/a", "keep")
}

func TestUndoApplyReviewRefusesNewRestore(t *testing.T) {
	r := newRig(t)
	r.write("report", "original")
	r.expect(0, "", "Deleted report.", "rm", "report")
	r.write("draft", "working")
	r.write("report", "replacement")
	preview := undoJSON(t, r, "2", "3")
	r.expect(0, "report -> final\n", "", "mv", "report", "final")
	// Restoring report became possible. Refuse even the unchanged deletion.
	status, out, msg := r.cli(preview, "undo", "--apply-review", "-", "--json")
	if status != ExitConflict || out != "" || !strings.Contains(msg, "Review it again") ||
		r.seq() != 5 || r.read("draft") != "working" || r.read("final") != "replacement" {
		t.Fatal(status, out, msg)
	}
}

func TestUndoApplyReviewAfterAuthorRestores(t *testing.T) {
	r := newRig(t)
	file := r.write("report", "keep")
	flags := []string{"--by", "Ann", "--since", "1h"}
	old := undoJSON(t, r, flags...)
	if status, _, msg := r.cli("", "undo", "1", "--yes"); status != 0 {
		t.Fatal(status, msg)
	}
	fileIDRig{rig: r}.ops(api.Op{Kind: api.OpRestore, ID: file.ID, Base: 2})
	if status, _, msg := r.cli(old, "undo", "--apply-review", "-"); status != ExitConflict || r.seq() != 3 || r.read("report") != "keep" {
		t.Fatal(status, msg)
	}
	r.expect(ExitConflict, "", "brought back", "undo", "--by", "Ann", "--since", "1h", "--yes")
	fresh := undoJSON(t, r, flags...)
	if status, _, msg := r.cli(fresh, "undo", "--apply-review", "-"); status != 0 || !strings.Contains(fresh, "earlier undo") || r.seq() != 4 {
		t.Fatal(status, msg, fresh)
	}
}

func TestUndoApplyReviewChangedGrant(t *testing.T) {
	r := newPreviewRig(t)
	r.write("team/new", "keep")
	r.drive = r.robot("team")
	preview := undoJSON(t, r.rig, "2")
	r.drive = r.seed // the same file and revision, now with the whole drive visible
	if status, _, msg := r.cli(preview, "undo", "--apply-review", "-"); status != ExitConflict || r.seq() != 2 {
		t.Fatal(status, msg)
	}
}

func TestUndoApplyReviewSharedDelete(t *testing.T) {
	r := newPreviewRig(t)
	r.drive = r.seed
	op := previewPut("folder/shared", "same")
	r.ops(op)
	old := undoJSON(t, r.rig, "2")
	r.ops(op) // another save requested the same file, without changing its revision
	if status, _, msg := r.cli(old, "undo", "--apply-review", "-"); status != ExitConflict {
		t.Fatal(status, msg)
	}
	r.expect(ExitConflict, "", "Another save", "undo", "2", "--yes")
	fresh := undoJSON(t, r.rig, "2")
	if !strings.Contains(fresh, `"shared_create":true`) {
		t.Fatal(fresh)
	}
	if status, _, msg := r.cli(fresh, "undo", "--apply-review", "-"); status != 0 {
		t.Fatal(status, msg)
	}
	if _, err := r.drive.Stat(t.Context(), op.Path); api.CodeOf(err) != api.CodeNotFound {
		t.Fatal("shared file still present", err)
	}
}

func TestUndoApplyReviewNeedsWholePreview(t *testing.T) {
	r := newRig(t)
	r.write("one", "keep")
	preview := undoJSON(t, r, "1")
	for _, input := range []string{
		"", "null", "{}", preview + preview, preview + "!", `{"seqs":[1],"commits":[],"done":[],"left":[]}`,
		strings.Replace(preview, `"review":`, `"review":"","old":`, 1),
		strings.Replace(preview, `"seqs":[1]`, `"seqs":[]`, 1),
		strings.Replace(preview, `"path":"one"`, `"path":"other"`, 1),
		strings.Replace(preview, `"drive":`, `"drive":"","drive":`, 1),
	} {
		if status, out, msg := r.cli(input, "undo", "--apply-review", "-", "--json"); status != ExitUsage || out != "" || r.seq() != 1 {
			t.Fatalf("accepted %q: %d %q %q", input, status, out, msg)
		}
	}
	for _, extra := range [][]string{{"1"}, {"--yes"}, {"--dry-run"}, {"--session=x"}, {"--by=x"}, {"--since=1h"}, {"--in="}, {"--drive=x"}, {"--apply-review", "-"}} {
		if status, _, msg := r.cli(preview, append([]string{"undo", "--apply-review", "-"}, extra...)...); status != ExitUsage {
			t.Fatalf("%v: %d %q", extra, status, msg)
		}
	}
	r.expect(ExitUsage, "", "--apply-review", "undo", "1", "--yes", "--apply-review=")
	if status, _, _ := r.cli("", "undo", "--apply-review", filepath.Join(t.TempDir(), "missing")); status == 0 || r.seq() != 1 {
		t.Fatal("missing preview applied")
	}
}

func TestUndoApplyReviewPartial(t *testing.T) {
	r := newRig(t)
	fileIDRig{rig: r}.ops(previewPut("one", "a"), previewPut("two", "b"))
	r.seed = r.drive
	r.write("two", "later")
	preview := undoJSON(t, r, "1")
	status, out, msg := r.cli(preview, "undo", "--apply-review", "-", "--json")
	var got history.Result
	if err := json.Unmarshal([]byte(out), &got); err != nil || status != ExitConflict || msg != "" ||
		!slices.Equal(got.Commits, []int64{3}) || len(got.Done) != 1 || got.Done[0].Path != "one" ||
		len(got.Left) != 1 || got.Left[0].Path != "two" || r.read("two") != "later" {
		t.Fatal(status, out, msg, err)
	}
	if status, _, msg := r.cli(out, "undo", "--apply-review", "-"); status != ExitUsage || r.seq() != 3 {
		t.Fatal("accepted an apply result as a preview", status, msg)
	}
}

func TestUndoApplyReviewInterrupted(t *testing.T) {
	r := newPreviewRig(t)
	r.drive = r.seed
	var ops []api.Op
	for i := range api.MaxOps {
		ops = append(ops, api.Op{Kind: api.OpMkdir, Path: fmt.Sprintf("part-%04d", i)})
	}
	r.ops(ops...)
	r.ops(api.Op{Kind: api.OpMkdir, Path: "last"})
	preview := undoJSON(t, r.rig, "2", "3")
	r.drive = &cutOff{Drive: r.seed, left: 1, err: api.Errorf(api.CodeUnauthorized, "Sign in again.")}
	status, out, msg := r.cli(preview, "undo", "--apply-review", "-", "--json")
	var got struct {
		history.Result
		Incomplete bool `json:"incomplete"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || status != ExitDenied || !got.Incomplete ||
		!slices.Equal(got.Seqs, []int64{2, 3}) || !slices.Equal(got.Commits, []int64{4}) || len(got.Done) != api.MaxOps ||
		!strings.Contains(msg, "bonito undo 4") || !strings.Contains(msg, "--dry-run") {
		t.Fatalf("partial: %d %v %d done %q %v", status, got.Commits, len(got.Done), msg, err)
	}
	r.drive = r.seed
	if status, _, msg := r.cli(preview, "undo", "--apply-review", "-"); status != ExitConflict || r.seq() != 4 {
		t.Fatalf("reused the interrupted plan: %d %q", status, msg)
	}
}
