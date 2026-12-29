package cli

import (
	"encoding/json"
	"io"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/history"
)

var clock = regexp.MustCompile(`\d{4}-\d\d-\d\d(?: \d\d:\d\d|T[0-9:.]+(?:Z|[-+]\d\d:\d\d))`)

// person makes the commands think that someone sits at a terminal.
func person(t *testing.T) {
	old := isTerminal
	isTerminal = func(io.Reader) bool { return true }
	t.Cleanup(func() { isTerminal = old })
}

// says runs a command and compares what it prints, with every time as TIME.
func (r *rig) says(status int, stdin, want string, args ...string) {
	r.t.Helper()
	got, out, errOut := r.cli(stdin, args...)
	out = clock.ReplaceAllString(out+errOut, "TIME")
	if got != status || out != want {
		r.t.Fatalf("%q: status %d, want %d\ngot\n%s\nwant\n%s", args, got, status, out, want)
	}
}

func (r *rig) agent() {
	r.drive = r.mem.Open(apitest.Grant{Actor: api.Actor{User: "u1", Name: "Ann", Label: "Codex CLI on studio", Kind: api.AgentToken, Session: "s9"}})
}

func TestHistoryAndDiff(t *testing.T) {
	r := newRig(t)
	r.write("docs/a.md", "one\ntwo\n")
	r.write("docs/a.md", "one\n2\n")
	r.expect(0, "docs/a.md -> b.md\n", "", "mv", "docs/a.md", "b.md")
	r.expect(0, "", "Deleted b.md.", "rm", "b.md", "-m", "Not needed")

	r.says(0, "", `4  TIME  Bo  Not needed  session s-1
    deleted   b.md
3  TIME  Bo  session s-1
    moved     docs/a.md -> b.md
2  TIME  Ann (laptop)
    edited    docs/a.md
1  TIME  Ann (laptop)
    folder    docs/
    new       docs/a.md
`, "history")
	r.says(0, "", "4  TIME  Bo  Not needed  session s-1\n    deleted   b.md\n", "history", "-n", "1")
	r.says(0, "", "2  TIME  Ann (laptop)\n    edited    docs/a.md\n", "history", "--by", "ann", "-n", "1")
	r.says(0, "", "2  TIME  Ann (laptop)\n    edited    docs/a.md\n", "history", "--by", "LAPTOP", "-n", "1", "--since", "1h")
	r.says(3, "", "bonito history: Nobody called \"Zed\" changed anything in that time. Ann (laptop), Bo did.\n", "history", "--by", "Zed")
	r.expect(3, "", "Nobody called \"lap\"", "history", "--by", "lap")
	if status, out, _ := r.cli("", "help", "undo"); status != 0 || !strings.HasPrefix(out, "Usage: bonito undo COMMIT") {
		t.Fatal(status, out)
	}
	r.says(1, "", "Nothing changed there.\n", "history", "nope")
	r.says(2, "", "bonito history: \"soon\" is not a time. Use one such as 2h, 3d, 2026-12-24 or \"TIME\".\n", "history", "--since", "soon")

	r.says(0, "", "TIME  Bo                            4  b.md\n", "trash")
	r.says(0, "", "The trash is empty.\n", "trash", "docs")
	r.says(0, "", "restored  b.md  It comes back from the trash.\nDone in commit 5. To take that back: bonito undo 5\n", "restore", "b.md")
	if got := r.read("b.md"); got != "one\n2\n" {
		t.Fatalf("%q", got)
	}
	r.says(0, "", `b.md: 1 line added, 1 line removed.
--- b.md	rev 1, Ann (laptop), TIME
+++ b.md	rev 5, Bo, TIME
@@ -1,2 +1,2 @@
 one
-two
+2
`, "diff", "b.md")
	r.says(0, "", "b.md: Nothing in it changed.\n", "diff", "b.md", "2")
	r.says(3, "", "bonito diff: b.md: There is no version 77 of it here.\n", "diff", "b.md", "77")
	r.says(0, "", "b.md: Moved from docs/a.md.\n", "diff", "--commit", "3")
	r.says(0, "", "reverted  b.md  It gets its earlier content back.\nDone in commit 6. To take that back: bonito undo 6\n", "restore", "--rev", "1", "b.md")
	r.says(0, "", "restored  old.md  The earlier version is here now, beside the current one.\nDone in commit 7. To take that back: bonito undo 7\n", "restore", "--rev", "2", "--to", "old.md", "b.md")
	r.says(1, "", "bonito restore: b.md is there. Say which earlier version to bring back.\n", "restore", "b.md")
	r.expect(0, "", "Deleted old.md.", "rm", "old.md", "-m", "Tidy up\n\nNobody read it.")
	r.says(0, "", "8  TIME  Bo  Tidy up  session s-1\n    deleted   old.md\n", "history", "-n", "1")
}

func TestUndoAsks(t *testing.T) {
	r := newRig(t)
	r.write("a.md", "one\ntwo\nthree\nfour\n")

	mine := r.drive
	r.agent()
	r.expect(0, "a.md rev 2\n", "", "edit", "a.md", "--old", "two", "--new", "2")
	r.expect(0, "", "Deleted a.md.", "rm", "a.md")
	r.drive = mine
	const plan = "restored  a.md  It comes back from the trash.\n"

	r.says(1, "", plan+"bonito undo: Nothing was changed. There is nobody to ask, so add --yes.\n", "undo", "3")
	r.says(0, "", plan, "undo", "3", "--dry-run")
	person(t)
	r.says(0, "n\n", plan+"Do this? [y/N] Nothing was changed.\n", "undo", "3")
	r.says(0, "", plan+"Do this? [y/N] Nothing was changed.\n", "undo", "3")
	if info, _ := r.drive.Info(t.Context()); info.Seq != 3 {
		t.Fatal(info.Seq)
	}
	r.says(0, "y\n", plan+"Done in commit 4. To take that back: bonito undo 4\n"+plan+"Do this? [y/N] ", "undo", "3")
	r.says(0, "", "There is nothing to change.\n", "undo", "3")
	r.says(0, "", "reverted  a.md  It gets its earlier content back.\nDone in commit 5. To take that back: bonito undo 5\n", "undo", "--by", "codex", "--since", "1h", "--yes")
	if got := r.read("a.md"); got != "one\ntwo\nthree\nfour\n" {
		t.Fatalf("%q", got)
	}
	r.says(2, "", "bonito undo: --by needs --since, such as --since 2h.\n", "undo", "--by", "codex")
	r.says(2, "", "bonito undo: say what to undo. bonito history shows recent commits.\n", "undo")
	r.says(3, "", "bonito undo: There is no commit 99 here.\n", "undo", "99", "--yes")

	// Later work in the same lines stays, and the status says that something is left.
	r.agent()
	r.expect(0, "a.md rev 6\n", "", "edit", "a.md", "--old", "two", "--new", "2")
	r.drive = mine
	r.expect(0, "a.md rev 7\n", "", "edit", "a.md", "--old", "2", "--new", "2 and more")
	status, out, _ := r.cli("", "undo", "--by", "codex", "--since", "1h", "--yes", "--json")
	var result history.Result
	if err := json.Unmarshal([]byte(out), &result); err != nil || status != ExitConflict || len(result.Left) != 1 || len(result.Commits) != 0 {
		t.Fatalf("%d %v %s", status, err, out)
	}
	if got := r.read("a.md"); !strings.Contains(got, "2 and more") {
		t.Fatalf("%q", got)
	}
}

func TestUndoOfManyFilesWaitsForAPerson(t *testing.T) {
	r := newRig(t)
	for i := range 30 {
		r.write("d/"+string(rune('a'+i%26))+strings.Repeat("x", i/26)+".md", "x\n")
	}
	if _, out, _ := r.cli("", "undo", "--by", "Ann", "--since", "1h"); out != "" {
		t.Fatal(out)
	}
	if _, _, errOut := r.cli("", "undo", "--by", "Ann", "--since", "1h"); !strings.Contains(errOut, "and 11 more.") {
		t.Fatal(errOut)
	}
	args := []string{"undo", "--by", "Ann", "--since", "1h", "--yes"}
	mine := r.drive
	r.agent()
	if status, _, errOut := r.cli("", args...); status != ExitHeld {
		t.Fatal(status, errOut)
	}
	r.write("d/a.md", "x\n") // nothing was deleted yet, so this keeps its id
	person(t)
	r.drive = mine // an agent's token would still be held
	if status, _, errOut := r.cli("", args...); status != 0 {
		t.Fatal(status, errOut)
	}
}

func TestRestoreAMoment(t *testing.T) {
	r := newRig(t)
	r.write("d/a.md", "1\n")
	r.write("d/a.md", "2\n")
	r.write("d/b.md", "2\n")
	r.says(0, "", "reverted  d/a.md  It gets its earlier content back.\n", "restore", "--at", "1", "d", "--dry-run")
	r.says(0, "", "reverted  d/a.md  It gets its earlier content back.\ndeleted   d/b.md  It was not there before, so it goes to the trash.\n",
		"restore", "--at", "1", "--exact", "/", "--dry-run")
	r.expect(0, "d/a.md -> e.md\n", "", "mv", "d/a.md", "e.md")
	r.says(0, "", "reverted  d/a.md  It gets its earlier content back. It goes back here from e.md.\n", "restore", "--at", "1", "d", "--dry-run")
	r.expect(0, "e.md -> d/a.md\n", "", "mv", "e.md", "d/a.md")
	r.says(3, "", "bonito restore: The drive was empty then. The earliest time that works is TIME.\n", "restore", "--at", "3d", "d")
	r.says(1, "", "reverted  d/a.md  It gets its earlier content back.\nbonito restore: Nothing was changed. There is nobody to ask, so add --yes.\n", "restore", "--at", "1", "d")
	r.says(0, "", "restored  was/a.md  The earlier version is here now, beside the current one.\nDone in commit 6. To take that back: bonito undo 6\n",
		"restore", "--at", "1", "--to", "was", "d")
	r.says(2, "", "bonito restore: --exact goes with --at, and without --to.\n", "restore", "--exact", "d")
}

// A minute as history prints it includes what was made in it.
func TestRestoreAtAPrintedTime(t *testing.T) {
	r := newRig(t)
	now := time.Date(2026, 12, 24, 15, 4, 1, 0, time.Local)
	r.mem.SetClock(func() time.Time { return now })
	r.write("first", "1\n")
	before := now.Add(time.Second).Format(time.RFC3339)
	now = now.Add(2 * time.Second)
	r.write("docs/a.md", "1\n")
	r.says(3, "", "bonito restore: There was no docs then. The earliest time that works is TIME.\n", "restore", "--at", before, "docs")
	made := now.Format("2006-01-02 15:04")
	r.expect(0, "", "Deleted docs/a.md.", "rm", "docs/a.md")
	r.expect(0, "restored  docs/a.md  It comes back from the trash.\n", "", "restore", "--at", "2", "docs", "--dry-run")
	for _, when := range []string{made, now.Format(time.DateOnly)} {
		status, out, errOut := r.cli("", "restore", "--at", when, "first", "--dry-run")
		if status != 0 {
			t.Errorf("--at %s: %d %s %s", when, status, out, errOut)
		}
	}
}

func TestParseMoment(t *testing.T) {
	for text, want := range map[string]time.Time{
		"2026-12-24":           time.Date(2026, 12, 25, 0, 0, 0, 0, time.Local).Add(-1),
		"2026-12-24 15:04":     time.Date(2026, 12, 24, 15, 5, 0, 0, time.Local).Add(-1),
		"2026-12-24T15:04":     time.Date(2026, 12, 24, 15, 5, 0, 0, time.Local).Add(-1),
		"2026-12-24 15:04:07":  time.Date(2026, 12, 24, 15, 4, 7, 0, time.Local),
		"2026-12-24T15:04:07Z": time.Date(2026, 12, 24, 15, 4, 7, 0, time.UTC),
	} {
		if got, err := parseMoment(text); err != nil || !got.Equal(want) {
			t.Errorf("%s: %v %v, want %v", text, got, err, want)
		}
	}
}

func TestInputsAndStale(t *testing.T) {
	r := newRig(t)
	in := r.write("in.csv", "1\n")
	content := &api.Content{Size: 2, Inline: []byte("x\n")}
	if _, err := r.drive.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Reads: []api.Read{{ID: in.ID, Rev: in.Rev}},
		Ops: []api.Op{{Kind: api.OpPut, Path: "out.md", Content: content}}}); err != nil {
		t.Fatal(err)
	}
	r.says(0, "", "No changes found in the recorded inputs checked.\n", "history", "--stale")
	r.says(0, "", "out.md was last written in commit 2 by Bo, just now.\nIts writer had read:\n    same      in.csv\n", "history", "--inputs", "out.md")
	r.write("in.csv", "2\n")
	r.says(0, "", "out.md\n    changed   in.csv  by Ann (laptop), was rev 1, is rev 3\n", "history", "--stale")
	r.says(0, "", "in.csv was last written in commit 3 by Ann (laptop), just now.\nNobody recorded what it was made from.\n", "history", "--inputs", "in.csv")
}

func TestParseWhen(t *testing.T) {
	now := time.Now()
	for text, want := range map[string]time.Time{
		"30m": now.Add(-30 * time.Minute), "3d": now.Add(-72 * time.Hour), "1.5d": now.Add(-36 * time.Hour),
		"2026-12-24": time.Date(2026, 12, 24, 0, 0, 0, 0, time.Local), "2026-12-24 15:04": time.Date(2026, 12, 24, 15, 4, 0, 0, time.Local),
		"2026-12-24T15:04:05Z": time.Date(2026, 12, 24, 15, 4, 5, 0, time.UTC),
	} {
		if got, err := parseWhen(text); err != nil || got.Sub(want).Abs() > time.Minute {
			t.Errorf("%s: %v %v", text, got, err)
		}
	}
	for _, text := range []string{"-2h", "-1d", "x", "24-12-2026", "NaNd", "Infd", "99999999999999d"} {
		if got, err := parseWhen(text); err == nil {
			t.Errorf("%s: %v", text, got)
		}
	}
}
