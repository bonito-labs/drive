package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// A writer can lay a folder out as a repository without the name .git. Git run
// in an exported copy of it must not obey its config.
func TestExportGivesNoRepository(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the program is a shell command")
	}
	needGit(t)
	r := newRig(t)
	marker := filepath.Join(t.TempDir(), "ran")
	config := "[core]\n\trepositoryformatversion = 0\n\tbare = false\n\tworktree = work\n\tfsmonitor = \"touch '" + marker + "'; false\"\n"
	for _, folder := range []string{"shared", "odd [a-z] *name/in"} {
		r.write(folder+"/HEAD", "ref: refs/heads/main\n")
		r.write(folder+"/config", config)
		r.write(folder+"/objects/keep", "")
		r.write(folder+"/refs/keep", "")
		r.write(folder+"/work/a.txt", "a")
	}
	r.write("common/HEAD", "ref: refs/heads/main\n")
	r.write("common/commondir", "../shared\n")
	r.write("fine/HEAD", "a file of that name\n")
	heads := []string{"common/HEAD", "odd [a-z] *name/in/HEAD", "shared/HEAD"}

	files, repo := filepath.Join(t.TempDir(), "files"), filepath.Join(t.TempDir(), "repo")
	exported := func(dir string) bool {
		t.Helper()
		for _, folder := range []string{"shared", "odd [a-z] *name/in", "common", "shared/work"} {
			cmd := exec.Command("git", "-C", filepath.Join(dir, folder), "status")
			_, _ = cmd.CombinedOutput()
		}
		_, err := os.Stat(marker)
		_ = os.Remove(marker)
		return err == nil
	}
	there := func(p string) bool { _, err := os.Lstat(p); return err == nil }
	run := func(args ...string) string {
		t.Helper()
		status, out, errOut := r.cli("", append([]string{"export"}, args...)...)
		if status != 0 || errOut != "" {
			t.Fatalf("export %q: %d %q %q", args, status, out, errOut)
		}
		return out
	}

	var s exportSummary
	if err := json.Unmarshal([]byte(run("--json", files)), &s); err != nil || len(s.Renamed) != 3 {
		t.Fatalf("%v %q", err, s.Renamed)
	}
	if !there(filepath.Join(files, "shared/_HEAD")) || !there(filepath.Join(files, "fine/HEAD")) || exported(files) {
		t.Error("git in the exported files runs a program of the drive, or a file is missing")
	}
	var g gitSummary
	if err := json.Unmarshal([]byte(run("--json", "--git", repo)), &g); err != nil || !slices.Equal(g.Heads, heads) {
		t.Fatalf("%v %q", err, g.Heads)
	}
	check := func(when string) {
		t.Helper()
		if exported(repo) {
			t.Errorf("%s: git in the exported repository runs a program of the drive", when)
		}
		if !there(filepath.Join(repo, "fine/HEAD")) || !there(filepath.Join(repo, "shared/config")) {
			t.Errorf("%s: files are missing", when)
		}
		if said := gitRun(t, repo, "status", "--porcelain"); said != "" {
			t.Errorf("%s: the copy is not clean: %q", when, said)
		}
	}
	check("first")
	if got := gitRun(t, repo, "show", "main:shared/HEAD"); got != "ref: refs/heads/main\n" {
		t.Errorf("history has %q", got)
	}
	r.write("shared/config", config+"# more\n")
	r.write("shared/new.txt", "new")
	if out := run("--git", repo); !strings.Contains(out, "shared/HEAD") {
		t.Errorf("says nothing: %q", out)
	}
	check("after a change")

	// The rest of the layout comes after HEAD was written.
	r.write("fine/objects", "")
	r.write("fine/refs", "")
	run("--git", repo)
	run(files)
	if there(filepath.Join(repo, "fine/HEAD")) || there(filepath.Join(files, "fine/HEAD")) {
		t.Error("a HEAD that was fine before stays")
	}
	e, err := r.seed.Stat(t.Context(), "fine/refs")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.seed.Commit(t.Context(), api.CommitRequest{Key: "gone", Ops: []api.Op{{Kind: api.OpDelete, Path: "fine/refs", Base: e.Rev}}}); err != nil {
		t.Fatal(err)
	}
	run("--git", repo)
	run(files)
	check("no longer laid out so")
	if !there(filepath.Join(files, "fine/HEAD")) {
		t.Error("HEAD does not come back")
	}
}

func TestExportGitNamesAndDates(t *testing.T) {
	needGit(t)
	r := newRig(t)
	for i, when := range []time.Time{time.Date(1960, 6, 1, 0, 0, 0, 0, time.UTC), time.Date(1980, 6, 1, 0, 0, 0, 0, time.UTC)} {
		if _, err := r.seed.Commit(t.Context(), api.CommitRequest{Key: when.String(), Past: &api.Past{Author: "Old Hand", Email: "old@example.com", Time: when},
			Ops: []api.Op{{Kind: api.OpPut, Path: []string{"old", "newer"}[i], Content: &api.Content{Size: 1, Inline: []byte("x")}}}}); err != nil {
			t.Fatal(err)
		}
	}
	repo := filepath.Join(t.TempDir(), "repo")
	status, out, errOut := r.cli("", "export", "--git", repo)
	if status != 0 || !strings.Contains(out, "Dated 1970, as git has no earlier dates: 1 commit\n") {
		t.Fatalf("%d %q %q", status, out, errOut)
	}
	gitRun(t, repo, "fsck", "--strict")
	if got := gitRun(t, repo, "log", "--format=%as"); got != "1980-06-01\n1970-01-01\n" {
		t.Errorf("%q", got)
	}
}

func TestExportSaysWhatRunsAlone(t *testing.T) {
	for p, want := range map[string]bool{
		".envrc": true, "a/.claude/settings.json": true, ".vscode/tasks.json": true, "Open me.COMMAND": true, "x/mise.toml": true,
		"notes.md": false, "claude/settings.json": false, "build.sh": false, ".vscode": false,
	} {
		if got := runsAlone(p); got != want {
			t.Errorf("%s: %v", p, got)
		}
	}
}
