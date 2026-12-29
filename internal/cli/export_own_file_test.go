package cli

import (
	"os"
	"path/filepath"
	"testing"
)

// A repository that has no commit yet can already hold files of the person's own.
func TestExportGitKeepsOwnFileInEmptyRepository(t *testing.T) {
	needGit(t)
	r := newRig(t)
	repo := filepath.Join(t.TempDir(), "repo")
	if status, out, errOut := r.cli("", "export", "--git", repo); status != 0 {
		t.Fatalf("empty: %d %q %q", status, out, errOut)
	}
	file := filepath.Join(repo, "notes.txt")
	if err := os.WriteFile(file, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.write("notes.txt", "drive")
	status, out, errOut := r.cli("", "export", "--git", repo)
	if data, err := os.ReadFile(file); status != ExitFailed || string(data) != "mine" {
		t.Fatalf("with a file in the way: %d %q %q, file %q %v", status, out, errOut, data, err)
	}
	// Once it is moved away the files are brought up to date.
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	status, out, errOut = r.cli("", "export", "--git", repo)
	if data, err := os.ReadFile(file); status != 0 || string(data) != "drive" {
		t.Fatalf("again: %d %q %q, file %q %v", status, out, errOut, data, err)
	}
}
