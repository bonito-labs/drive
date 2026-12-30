package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// Windows gives LongFileName.txt the short name LONGFI~1.TXT as well, so a file
// of the drive with that name would be written into it.
func needShortNames(t *testing.T) {
	t.Helper()
	dir := folder(t, map[string]string{"LongFileName.txt": ""})
	if _, err := os.Lstat(filepath.Join(dir, "longfi~1.txt")); err != nil {
		t.Skip("this volume gives no short names")
	}
}

func exportInto(t *testing.T, r *rig, out string) (int, exportSummary) {
	t.Helper()
	status, got, errOut := r.cli("", "export", "--json", out)
	var s exportSummary
	if err := json.Unmarshal([]byte(got), &s); err != nil {
		t.Fatalf("%d %q %q", status, got, errOut)
	}
	return status, s
}

func holds(t *testing.T, dir, name, want string) {
	t.Helper()
	if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != want {
		t.Errorf("%s holds %q, want %q, %v", name, got, want, err)
	}
}

func TestExportNameThatIsAShortName(t *testing.T) {
	needShortNames(t)
	// Exported together, both fit: Windows picks another short name.
	r := newRig(t)
	r.write("LongFileName.txt", "long")
	r.write("longfi~1.txt", "tilde")
	for range 5 {
		out := filepath.Join(t.TempDir(), "out")
		if status, s := exportInto(t, r, out); status != 0 {
			t.Fatalf("together: %d %+v", status, s)
		}
		holds(t, out, "LongFileName.txt", "long")
		holds(t, out, "longfi~1.txt", "tilde")
	}

	// Once the long name has the short one, the other cannot be written.
	r = newRig(t)
	r.write("LongFileName.txt", "same")
	out := filepath.Join(t.TempDir(), "out")
	exportInto(t, r, out)
	r.write("longfi~1.txt", "same")
	for _, content := range []string{"same", "changed"} {
		r.write("longfi~1.txt", content)
		status, s := exportInto(t, r, out)
		if status != ExitFailed || len(s.Failed) != 1 || !strings.Contains(s.Failed[0].Error, "LongFileName.txt") {
			t.Errorf("later, %s: %d %+v", content, status, s)
		}
		holds(t, out, "LongFileName.txt", "same")
	}
}

// A file that the drive no longer has must not take another one with it.
func TestExportDoesNotRemoveByShortName(t *testing.T) {
	needShortNames(t)
	r := newRig(t)
	r.write("longfi~1.txt", "same")
	out := filepath.Join(t.TempDir(), "out")
	exportInto(t, r, out)
	if err := os.Remove(filepath.Join(out, "longfi~1.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "LongFileName.txt"), []byte("same"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := r.seed.Commit(t.Context(), api.CommitRequest{Key: "d", Ops: []api.Op{{Kind: api.OpDelete, Path: "longfi~1.txt", Base: r.seq()}}}); err != nil {
		t.Fatal(err)
	}
	if status, s := exportInto(t, r, out); status != 0 || s.Removed != 0 {
		t.Errorf("%d %+v", status, s)
	}
	holds(t, out, "LongFileName.txt", "same")
}

func TestExportFolderThatIsAShortName(t *testing.T) {
	needShortNames(t)
	r := newRig(t)
	r.write("LongFolderName/x", "long")
	r.write("longfo~1/x", "tilde")
	out := filepath.Join(t.TempDir(), "out")
	status, s := exportInto(t, r, out)
	if status != ExitFailed || len(s.Failed) == 0 || !strings.Contains(s.Failed[0].Error, "LongFolderName") {
		t.Errorf("%d %+v", status, s)
	}
	holds(t, out, "LongFolderName/x", "long")
}

// A folder above the destination may be typed by its short name, as Windows
// itself does for the temporary folder of a long user name.
func TestExportBelowAShortName(t *testing.T) {
	needShortNames(t)
	r := newRig(t)
	r.write("a.txt", "a")
	top := folder(t, map[string]string{"LongFolderName/x": ""})
	for range 2 {
		if status, s := exportInto(t, r, filepath.Join(top, "longfo~1", "new", "out")); status != 0 {
			t.Fatalf("%d %+v", status, s)
		}
	}
	holds(t, top, "LongFolderName/new/out/a.txt", "a")
}

func TestExportGitNameThatIsAShortName(t *testing.T) {
	needGit(t)
	needShortNames(t)
	r := newRig(t)
	r.write("LongFileName.txt", "long")
	r.write("longfi~1.txt", "tilde")
	repo := filepath.Join(t.TempDir(), "repo")
	for range 2 {
		status, out, errOut := r.cli("", "export", "--git", repo)
		if status != ExitFailed || !strings.Contains(out, "longfi~1.txt") || !strings.Contains(out, "short name") {
			t.Fatalf("%d %q %q", status, out, errOut)
		}
	}
}

// A short name can appear while git checks out another file in the same
// update. Dropping it later must not unlink the long file or lose an edit.
func TestExportGitShortNameRecovery(t *testing.T) {
	needGit(t)
	needShortNames(t)
	for _, dir := range []string{"", "sub~1/"} {
		t.Run(dir+"files", func(t *testing.T) {
			r := newRig(t)
			long, alias := dir+"LongFileName.txt", dir+"longfi~1.txt"
			r.write("other~1.txt", "ok")
			r.write(long, "long")
			r.write(alias, "tilde")
			repo := filepath.Join(t.TempDir(), "repo")
			want := "long"
			for attempt := range 2 {
				n, out, errOut := r.cli("", "export", "--git", repo)
				if n != ExitFailed || !strings.Contains(out, alias) {
					t.Fatalf("clash: %d %q %q", n, out, errOut)
				}
				holds(t, repo, long, want)
				holds(t, repo, "other~1.txt", "ok")
				if attempt == 0 && dir != "" {
					want = "mine"
					if err := os.WriteFile(filepath.Join(repo, long), []byte(want), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			if _, err := r.seed.Commit(t.Context(), api.CommitRequest{Key: "drop", Ops: []api.Op{{Kind: api.OpDelete, Path: alias, Base: r.seq()}}}); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if n, out, errOut := r.cli("", "export", "--git", repo); n != 0 {
					t.Fatalf("recovery: %d %q %q", n, out, errOut)
				}
				holds(t, repo, long, want)
			}
			if gitRun(t, repo, "show", "main^:"+alias) != "tilde" || gitRun(t, repo, "show", "main:"+long) != "long" {
				t.Error("the history changed")
			}
		})
	}
}

func TestExportGitShortNameReplacement(t *testing.T) {
	needGit(t)
	needShortNames(t)
	r := newRig(t)
	r.write("longfi~1.txt", "same")
	repo := filepath.Join(t.TempDir(), "repo")
	if n, _, errOut := r.cli("", "export", "--git", repo); n != 0 {
		t.Fatal(errOut)
	}
	if err := os.Remove(filepath.Join(repo, "longfi~1.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "LongFileName.txt"), []byte("same"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := r.seed.Commit(t.Context(), api.CommitRequest{Key: "drop", Ops: []api.Op{{Kind: api.OpDelete, Path: "longfi~1.txt", Base: r.seq()}}}); err != nil {
		t.Fatal(err)
	}
	if n, out, errOut := r.cli("", "export", "--git", repo); n != ExitFailed || !strings.Contains(out, "short name") {
		t.Errorf("replacement: %d %q %q", n, out, errOut)
	}
	holds(t, repo, "LongFileName.txt", "same")
}
