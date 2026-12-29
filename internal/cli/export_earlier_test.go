package cli

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Include the Git metadata, staging area, and files the person wrote here.
func exportedFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	paths := map[string]string{}
	if err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		var data []byte
		if !e.IsDir() {
			data, err = os.ReadFile(p)
			if err != nil {
				return err
			}
		}
		paths[p] = fmt.Sprintf("%v %x", info.Mode(), sha256.Sum256(data))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return paths
}

func TestExportGitEarlierTarget(t *testing.T) {
	needGit(t)
	r := newRig(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	r.mem.SetClock(func() time.Time { return now })
	for _, p := range []string{"docs/report", "elsewhere", "elsewhere", "docs/report"} {
		now = now.Add(time.Hour)
		r.write(p, now.Format(time.Kitchen))
	}
	when := now.Add(-90 * time.Minute).Format(time.RFC3339)
	repo := filepath.Join(t.TempDir(), "copy")
	export := func(at string) (int, string, string) {
		return r.cli("", "export", "--git", repo, "--at", at, "x/docs")
	}
	// The date selects drive commit 2, but only commit 1 touched docs.
	if n, out, err := export(when); n != 0 || !strings.Contains(out, "up to commit 2") {
		t.Fatalf("initial export: %d %q %q", n, out, err)
	}
	if got := gitRun(t, repo, "show", "main:report"); got != "1:00AM" {
		t.Fatalf("wrong first snapshot: %q", got)
	}
	// Asking for the actual tip, or a newer commit in the same gap,
	// must keep the same Git commit.
	tip := gitRun(t, repo, "rev-parse", "main")
	for _, at := range []string{"1", "3"} {
		if n, out, err := export(at); n != 0 || !strings.Contains(out, "Added 0 commits") || gitRun(t, repo, "rev-parse", "main") != tip {
			t.Fatalf("continued at %s: %d %q %q", at, n, out, err)
		}
	}
	if n, _, err := export("4"); n != 0 {
		t.Fatalf("continued to next edit: %d %q", n, err)
	}
	if got := gitRun(t, repo, "show", "main:report"); got != "4:00AM" {
		t.Fatalf("wrong last snapshot: %q", got)
	}
	if n, out, err := export("4"); n != 0 || !strings.Contains(out, "Added 0 commits") {
		t.Fatalf("repeated current export: %d %q %q", n, out, err)
	}
	if err := os.WriteFile(filepath.Join(repo, "report"), []byte("a local edit"), 0600); err != nil {
		t.Fatal(err)
	}
	before := exportedFiles(t, repo)
	for _, at := range []string{"3", when} {
		n, out, err := export(at)
		if n != ExitFailed || out != "" || !strings.Contains(err, "new folder") || !strings.Contains(err, "commit 4") {
			t.Errorf("earlier export %s: %d %q %q", at, n, out, err)
		}
		if !maps.Equal(before, exportedFiles(t, repo)) {
			t.Fatal("refusal changed the destination")
		}
	}
}
