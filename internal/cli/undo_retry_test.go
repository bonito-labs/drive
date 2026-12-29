package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
)

// cutOff refuses every commit once left reaches zero.
type cutOff struct {
	api.Drive
	left int
	err  error
}

func (d *cutOff) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	if d.left--; d.left < 0 {
		return api.CommitResult{}, d.err
	}
	return d.Drive.Commit(ctx, req)
}

func TestScriptRepeatsAPartialUndo(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		status    int
		takenBack bool
	}{
		{"unavailable", api.Errorf(api.CodeUnavailable, "Cannot reach the server."), ExitConflict, false},
		{"busy", api.Errorf(api.CodeStale, "It changed."), ExitConflict, true},
		{"signed out", api.Errorf(api.CodeUnauthorized, "Sign in again."), ExitDenied, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			owner := r.drive
			for _, n := range []int{api.MaxOps, 1} {
				var ops []api.Op
				for i := range n {
					ops = append(ops, api.Op{Kind: api.OpMkdir, Path: fmt.Sprintf("part-%d-%04d", n, i)})
				}
				if _, err := r.seed.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: ops}); err != nil {
					t.Fatal(err)
				}
			}
			live := func() int {
				status, out, msg := r.cli("", "ls")
				if status != 0 {
					t.Fatal(status, msg)
				}
				return strings.Count(out, "\n")
			}
			script := []string{"undo", "1", "2", "--yes", "--json"}

			r.drive = &cutOff{Drive: owner, left: 1, err: tc.err}
			status, out, msg := r.cli("", script...)
			var result struct {
				history.Result
				Incomplete bool `json:"incomplete"`
			}
			if err := json.Unmarshal([]byte(out), &result); err != nil || status != tc.status ||
				!result.Incomplete || !slices.Equal(result.Commits, []int64{3}) || len(result.Done) != api.MaxOps || live() != 1 {
				t.Fatalf("partial: %d, %v, %d done, %d live, %q, %v", status, result.Commits, len(result.Done), live(), msg, err)
			}
			for _, want := range []string{"1000 changes in commit 3", "bonito undo 3", "--dry-run"} {
				if !strings.Contains(msg, want) {
					t.Errorf("missing %q in %q", want, msg)
				}
			}
			if strings.Contains(msg, "Try again") {
				t.Errorf("advises a blind retry: %q", msg)
			}

			r.drive = owner
			if !tc.takenBack {
				if status, out, msg := r.cli("", script...); status != 0 || live() != 0 || strings.Contains(out, `"incomplete"`) {
					t.Fatalf("the rest: %d, %d live, %q", status, live(), msg)
				}
				return
			}
			if _, err := history.Undo(t.Context(), r.seed, history.Selection{Seqs: []int64{3}}, history.Options{}); err != nil || live() != api.MaxOps+1 {
				t.Fatal(live(), err)
			}
			status, out, msg = r.cli("", script...)
			if status != ExitConflict || out != "" || !strings.Contains(msg, "ommit 4") || live() != api.MaxOps+1 {
				t.Fatalf("blind repeat: %d, %q, %d live, %q", status, out, live(), msg)
			}
			if status, out, _ := r.cli("", "undo", "1", "2", "--dry-run"); status != 0 || !strings.Contains(out, "ommit 4") {
				t.Fatalf("dry run: %d, %.300q", status, out)
			}
			if status, _, msg := r.cli("", "undo", "1", "2", "4", "--yes"); status != 0 || live() != 0 {
				t.Fatalf("explicit: %d, %d live, %q", status, live(), msg)
			}
		})
	}
}

func TestScriptRepeatsAnUndoOfAPersonWhoRestoredAFile(t *testing.T) {
	r := newRig(t)
	e := r.write("a.md", "a")
	script := []string{"undo", "--by", "Ann", "--since", "1h", "--yes"}
	if status, _, msg := r.cli("", script...); status != 0 {
		t.Fatal(status, msg)
	}
	if _, err := r.seed.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpRestore, ID: e.ID, Base: 2}}}); err != nil {
		t.Fatal(err)
	}
	if status, _, msg := r.cli("", script...); status != ExitConflict || !strings.Contains(msg, "ommit 3 brought back") || r.read("a.md") != "a" {
		t.Fatal("blind repeat", status, msg)
	}
	if status, _, msg := r.cli("", "undo", "3", "--yes"); status != 0 {
		t.Fatal("explicit", status, msg)
	}
	if _, err := r.seed.Stat(t.Context(), "a.md"); api.CodeOf(err) != api.CodeNotFound {
		t.Fatal(err)
	}
}
