package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/bonito-labs/drive/internal/api"
)

// An update of the files next to the history can stop half way. What it had
// written must not count as changed by the person from then on.
func TestExportGitGoesOnAfterAHeldFile(t *testing.T) {
	needGit(t)
	r := newRig(t)
	r.write("a.txt", "a1")
	r.write("z.txt", "z1")
	repo := filepath.Join(t.TempDir(), "repo")
	if status, out, errOut := r.cli("", "export", "--git", repo); status != 0 {
		t.Fatalf("%d %q %q", status, out, errOut)
	}
	r.write("a.txt", "a2")
	r.write("z.txt", "z2")
	name, err := windows.UTF16PtrFromString(filepath.Join(repo, "z.txt"))
	if err != nil {
		t.Fatal(err)
	}
	// Others may read it, not replace it.
	held, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	status, out, errOut := r.cli("", "export", "--git", repo)
	if err := windows.CloseHandle(held); err != nil {
		t.Fatal(err)
	}
	if status != ExitFailed {
		t.Fatalf("held: %d %q %q", status, out, errOut)
	}
	if status, out, errOut = r.cli("", "export", "--git", repo); status != 0 {
		t.Fatalf("let go: %d %q %q", status, out, errOut)
	}
	holds(t, repo, "a.txt", "a2")
	holds(t, repo, "z.txt", "z2")
}

func TestExportGitGoesOnAfterADeviceName(t *testing.T) {
	needGit(t)
	r := newRig(t)
	r.write("ok.txt", "ok")
	r.write("COM¹", "c")
	repo := filepath.Join(t.TempDir(), "repo")
	for range 2 {
		status, out, errOut := r.cli("", "export", "--git", repo)
		if status != ExitFailed || !strings.Contains(errOut, "COM¹") {
			t.Fatalf("%d %q %q", status, out, errOut)
		}
	}
	// A file of the person's own, made meanwhile, stays theirs.
	mine := filepath.Join(repo, "mine.txt")
	if err := os.WriteFile(mine, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := r.seed.Commit(t.Context(), api.CommitRequest{Key: "d", Ops: []api.Op{{Kind: api.OpDelete, Path: "COM¹", Base: r.seq()}}}); err != nil {
		t.Fatal(err)
	}
	r.write("new.txt", "new")
	if status, out, errOut := r.cli("", "export", "--git", repo); status != 0 {
		t.Fatalf("without it: %d %q %q", status, out, errOut)
	}
	holds(t, repo, "ok.txt", "ok")
	holds(t, repo, "new.txt", "new")
	holds(t, repo, "mine.txt", "mine")
}
