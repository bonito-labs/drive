package cli

import (
	"path/filepath"
	"strings"
	"testing"
)

// Git for Windows reads a:b.txt at the top as a path on drive a, and refused the
// whole history for it.
func TestExportGitNameLikeADriveLetter(t *testing.T) {
	needGit(t)
	r := newRig(t)
	r.write("ok.txt", "ok")
	r.write("a:b.txt", "x")
	r.write("é:e.txt", "x")
	repo := filepath.Join(t.TempDir(), "repo")
	status, out, errOut := r.cli("", "export", "--git", repo)
	if status != ExitFailed || !strings.Contains(out, "git does not allow the name") || !strings.Contains(out, "a:b.txt") {
		t.Fatalf("%d %q %q", status, out, errOut)
	}
	holds(t, repo, "ok.txt", "ok")
	if got := gitRun(t, repo, "ls-tree", "--name-only", "main"); strings.TrimSpace(got) != "ok.txt" {
		t.Errorf("the history has %q", got)
	}
	// A receipt made by an older version can describe an incomplete tree.
	gitRun(t, repo, "config", "bonito.checked", strings.TrimSpace(gitRun(t, repo, "rev-parse", "main")))
	for range 2 {
		status, out, errOut = r.cli("", "export", "--git", repo, "--json")
		if status != ExitFailed || !strings.Contains(out, `"names_git_cannot_hold":["a:b.txt","é:e.txt"]`) {
			t.Fatalf("unchanged: %d %q %q", status, out, errOut)
		}
	}
	r.write("ok.txt", "more")
	if status, out, errOut = r.cli("", "export", "--git", repo); status != ExitFailed || !strings.Contains(out, "a:b.txt") {
		t.Fatalf("again: %d %q %q", status, out, errOut)
	}
	holds(t, repo, "ok.txt", "more")
	if status, out, errOut = r.cli("", "rm", "./a:b.txt", "./é:e.txt"); status != 0 {
		t.Fatalf("remove: %d %q %q", status, out, errOut)
	}
	if status, out, errOut = r.cli("", "export", "--git", repo); status != 0 {
		t.Fatalf("after removal: %d %q %q", status, out, errOut)
	}
}
