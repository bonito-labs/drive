package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// The commit reached the drive, but the importer was stopped before its reply.
type interruptedImport struct {
	api.Drive
	stop context.CancelFunc
}

func (d interruptedImport) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	result, err := d.Drive.Commit(ctx, req)
	if err != nil {
		return result, err
	}
	d.stop()
	return api.CommitResult{}, api.Errorf(api.CodeUnavailable, "lost reply")
}

func TestImportResumeAfterLostReply(t *testing.T) {
	r := newRig(t)
	useDrive(t, r, "team")
	r.write("in/blocked", "theirs")
	blob := strings.Repeat("x", api.MaxInline+1)
	root := folder(t, map[string]string{
		"blocked/a": "a", "blocked/b": "b", "changed": "old",
		"empty": "", "sub/blob": blob, ".git/config": "local",
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	d := r.drive
	r.drive = interruptedImport{d, cancel}
	var out, stderr strings.Builder
	env := Env{Stdout: &out, Stderr: &stderr, Getenv: func(string) string { return "" }}
	status := run(ctx, env, []string{"import", "--json", root, "team/in"})
	r.drive = d
	var s importSummary
	if err := json.Unmarshal([]byte(out.String()), &s); err != nil || status != ExitFailed || !s.Stopped ||
		s.Sent != 0 || s.Send != 3 || s.Found != 3 || s.LeftOut[".git"] != 1 {
		t.Fatalf("stop: %d %+v %v", status, s, err)
	}
	if !strings.Contains(stderr.String(), "confirmed 0 of") {
		t.Errorf("the drive committed three files but the reply was lost: %q", stderr.String())
	}
	old, err := r.seed.Stat(t.Context(), "in/changed")
	if err != nil || r.read("in/changed") != "old" || r.read("in/sub/blob") != blob || r.read("in/empty") != "" {
		t.Fatal("missing committed file", err)
	}
	for p, text := range map[string]string{"changed": "new", "late": "later"} {
		if err := os.WriteFile(filepath.Join(root, p), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	before := r.seq()
	for i := range 2 {
		status, s := r.imported(root, "team/in")
		if status != ExitConflict || s.Found != 4 || s.Sent != 1-i || s.Same != 2+i ||
			!slices.Equal(s.Conflicts, []string{"in/blocked", "in/changed"}) || r.seq() != before+1 {
			t.Errorf("resume %d: status %d, %+v, sequence %d", i, status, s, r.seq())
		}
	}
	if r.read("in/changed") != "old" || r.read("in/blocked") != "theirs" || r.read("in/late") != "later" {
		t.Fatal("retry overwrote a conflict or missed a new file")
	}
	status, printed, _ := r.cli("", "import", "--replace", root, "team/in")
	if status != ExitConflict || !strings.Contains(printed, "in/blocked") || !strings.Contains(printed, "rename one") ||
		r.read("in/changed") != "new" || r.read("in/blocked") != "theirs" {
		t.Errorf("replace: status %d, %q", status, printed)
	}
	prior, err := apitest.ReadAll(t.Context(), r.seed, old.ID, old.Rev)
	if err != nil || string(prior) != "old" {
		t.Fatal("lost previous revision", err)
	}
}

func TestImportExecutableChange(t *testing.T) {
	r := newRig(t)
	root := folder(t, map[string]string{"tool": "same content"})
	if status, s := r.imported(root); status != 0 || s.Sent != 1 {
		t.Fatal(status, s)
	}
	for _, mode := range []os.FileMode{0o755, 0o644} {
		if err := os.Chmod(filepath.Join(root, "tool"), mode); err != nil {
			t.Fatal(err)
		}
		seq := r.seq()
		if runtime.GOOS == "windows" {
			if status, s := r.imported("--replace", root); status != 0 || s.Same != 1 || r.seq() != seq {
				t.Fatal(status, s)
			}
			continue
		}
		if status, s := r.imported(root); status != ExitConflict || !slices.Equal(s.Conflicts, []string{"tool"}) || s.Same != 0 || r.seq() != seq {
			t.Errorf("mode %o: %d %+v", mode, status, s)
		}
		if status, s := r.imported("--dry-run", "--replace", root); status != 0 || s.Send != 1 || s.Sent != 0 || r.seq() != seq {
			t.Errorf("preview %o: %d %+v", mode, status, s)
		}
		status, s := r.imported("--replace", root)
		e, err := r.seed.Stat(t.Context(), "tool")
		if err != nil || status != 0 || s.Sent != 1 || e.Exec != (mode&0o111 != 0) || r.seq() != seq+1 {
			t.Fatalf("replace %o: %d %+v exec=%v %v", mode, status, s, e.Exec, err)
		}
		if status, s := r.imported("--replace", root); status != 0 || s.Same != 1 || r.seq() != seq+1 {
			t.Errorf("duplicate %o: %d %+v", mode, status, s)
		}
	}
}
