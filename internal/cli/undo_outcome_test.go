package cli

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/history"
)

func TestUndoPreviewOutcomes(t *testing.T) {
	const original = "Cover: white\nPaper: silk\nCopies: 20\nSize: A5\nBinding: sewn\n"
	const edited = "Cover: black\nPaper: silk\nCopies: 20\nSize: A5\nBinding: sewn\n"
	for _, tc := range []struct {
		name, edit, later, want string
		done, left              int
		warning                 string
	}{
		{"one line between edits", edited, strings.Replace(edited, "20", "50", 1), strings.Replace(original, "20", "50", 1), 1, 0, ""},
		{"already reverted", edited, original, original, 0, 0, ""},
		{"blocked", edited, strings.Replace(edited, "black", "blue", 1), strings.Replace(edited, "black", "blue", 1), 0, 1, "nothing to change"},
		{"partial file", strings.Replace(edited, "sewn", "glued", 1), strings.Replace(edited, "sewn", "stapled", 1), strings.Replace(original, "sewn", "stapled", 1), 1, 1, "only part"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.write("order.txt", original)
			r.write("order.txt", tc.edit)
			r.seed = r.drive
			r.write("order.txt", tc.later)
			check := func(seq int64, want string) {
				t.Helper()
				info, err := r.drive.Info(t.Context())
				if err != nil || info.Seq != seq || r.read("order.txt") != want {
					t.Fatalf("at %d, want %d and %q, got %q: %v", info.Seq, seq, want, r.read("order.txt"), err)
				}
			}
			run := func(flag string, status int) history.Result {
				t.Helper()
				code, out, stderr := r.cli("", "undo", "2", flag, "--json")
				var result history.Result
				if err := json.Unmarshal([]byte(out), &result); err != nil || code != status || stderr != "" || !slices.Equal(result.Seqs, []int64{2}) {
					t.Fatalf("%s: %d, %s %s, %v", flag, code, out, stderr, err)
				}
				return result
			}
			plan := run("--dry-run", 0)
			if len(plan.Commits) != 0 || len(plan.Done) != tc.done || len(plan.Left) != tc.left {
				t.Fatalf("wrong plan: %+v", plan)
			}
			check(3, tc.later)
			code, text, stderr := r.cli("", "undo", "2", "--dry-run")
			if code != 0 || !strings.Contains(text, tc.warning) || strings.Contains(text, "exit 4") != (tc.left > 0) {
				t.Errorf("preview: %d, %q %q", code, text, stderr)
			}
			if tc.done > 0 && tc.left > 0 {
				person(t)
				code, out, prompt := r.cli("n\n", "undo", "2")
				before, _, asked := strings.Cut(prompt, "Do this?")
				if code != 0 || out != "" || !asked || !strings.Contains(before, "exit 4") {
					t.Errorf("partial confirmation: %d, %q %q", code, out, prompt)
				}
			}
			check(3, tc.later)

			// A script can tell whether this plan changes anything and whether
			// anything stays, even when the same file occurs in both lists.
			status := 0
			if len(plan.Left) > 0 {
				status = ExitConflict
			}
			applied := run("--yes", status)
			if !slices.Equal(applied.Done, plan.Done) || !slices.Equal(applied.Left, plan.Left) ||
				len(applied.Commits) != tc.done {
				t.Fatalf("plan: %+v, applied: %+v", plan, applied)
			}
			check(3+int64(tc.done), tc.want)
		})
	}
}
