package cli

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/gitio"
)

func TestExportGitTransferredReceipt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a receiver that accepts a:b.txt at the root")
	}
	needGit(t)
	r := newRig(t)
	r.write("a:b.txt", "colon")
	r.write("a_b.txt", "literal")
	ctx := t.Context()
	info, err := r.drive.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// An earlier Windows client left the first file out and marked the tip checked.
	dir := filepath.Join(t.TempDir(), "repo")
	opt := gitio.Options{Ref: gitRef, Info: info, UpTo: info.Seq, WindowsGit: true}
	if _, err := openExportRepo(ctx, dir, info, "", &opt); err != nil {
		t.Fatal(err)
	}
	if _, err := fastImport(ctx, r.drive, dir, opt); err != nil {
		t.Fatal(err)
	}
	if got := gitRun(t, dir, "ls-tree", "--name-only", "main"); got != "a_b.txt\n" {
		t.Fatal(got)
	}
	tip := gitRun(t, dir, "rev-parse", "main")
	gitRun(t, dir, "config", "--local", "bonito.checked", strings.TrimSpace(tip))
	for _, advance := range []bool{false, true} {
		if advance {
			r.write("new.txt", "next")
		}
		n, out, errOut := r.cli("", "export", "--git", dir)
		if n != ExitFailed || !strings.Contains(errOut, "new folder") || gitRun(t, dir, "rev-parse", "main") != tip {
			t.Errorf("advance=%t: %d %q %q", advance, n, out, errOut)
		}
	}
}

func TestExportGitLegacyReceiptCheckedOnce(t *testing.T) {
	needGit(t)
	r := newRig(t)
	r.write("a_b.txt", "literal")
	dir := filepath.Join(t.TempDir(), "repo")
	if n, _, errOut := r.cli("", "export", "--git", dir); n != 0 {
		t.Fatal(errOut)
	}
	gitRun(t, dir, "config", "--local", "bonito.checked", strings.TrimSpace(gitRun(t, dir, "rev-parse", "main")))
	listed := 0
	r.drive = exportListing{Drive: r.drive, list: func(api.ListOptions, *api.EntryPage) error {
		listed++
		return nil
	}}
	for range 2 {
		if n, _, errOut := r.cli("", "export", "--git", dir); n != 0 || listed != 1 {
			t.Fatalf("listed %d times: %d %q", listed, n, errOut)
		}
	}
}
