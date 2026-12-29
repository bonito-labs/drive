package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/bulk"
)

func folder(t *testing.T, files map[string]string) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "src")
	for name, text := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func (r *rig) imported(args ...string) (int, importSummary) {
	r.t.Helper()
	status, out, errOut := r.cli("", append([]string{"import", "--json"}, args...)...)
	var s importSummary
	if err := json.Unmarshal([]byte(out), &s); err != nil {
		r.t.Fatalf("%d %q %q: %v", status, out, errOut, err)
	}
	return status, s
}

func (r *rig) seq() int64 {
	info, err := r.seed.Info(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	return info.Seq
}

func TestImport(t *testing.T) {
	r := newRig(t)
	useDrive(t, r, "team")
	big := strings.Repeat("big", 50000)
	root := folder(t, map[string]string{"a.txt": "a", "sub/b.txt": "b", "sub/big.bin": big, "empty": "",
		".git/config": "c", "node_modules/m/i.js": "j", "sub/node_modules/n.js": "n", "._a": "x"})
	wantLinks := 1
	if err := os.Symlink("a.txt", filepath.Join(root, "link")); err != nil {
		// syscall.ERROR_PRIVILEGE_NOT_HELD is only defined on Windows.
		const privilegeNotHeld = syscall.Errno(1314)
		if runtime.GOOS != "windows" || !errors.Is(err, privilegeNotHeld) {
			t.Fatal(err)
		}
		t.Logf("Cannot test link exclusion without Windows symlink privileges: %v", err)
		wantLinks = 0
	}

	status, s := r.imported("--dry-run", root, "team/in")
	if status != 0 || s.Send != 4 || s.SendBytes != int64(len(big)+2) || s.Sent != 0 || s.To != "in" || r.seq() != 0 {
		t.Fatalf("dry run: %d %+v, seq %d", status, s, r.seq())
	}
	status, s = r.imported(root, "team/in")
	if status != 0 || s.Sent != 4 || s.Same != 0 || s.LeftOut["node_modules"] != 2 || s.LeftOut[".git"] != 1 || s.LeftOut["._*"] != 1 || s.LeftOut["links"] != wantLinks {
		t.Fatalf("first: %d %+v", status, s)
	}
	if r.read("in/a.txt") != "a" || r.read("in/sub/big.bin") != big || r.read("in/empty") != "" {
		t.Error("content differs")
	}
	seq := r.seq()
	status, out, _ := r.cli("", "import", root, "team/in")
	if status != 0 || !strings.HasPrefix(out, "Imported 0 files (0 B) to x:in in ") || !strings.Contains(out, "Already there: 4.") || r.seq() != seq {
		t.Fatalf("again: %d %q, seq %d", status, out, r.seq())
	}

	r.write("in/a.txt", "theirs")
	if err := os.WriteFile(filepath.Join(root, "new"), []byte("n"), 0o644); err != nil {
		t.Fatal(err)
	}
	status, s = r.imported(root, "team/in")
	if status != ExitConflict || s.Sent != 1 || len(s.Conflicts) != 1 || s.Conflicts[0] != "in/a.txt" || r.read("in/a.txt") != "theirs" || r.read("in/new") != "n" {
		t.Fatalf("conflict: %d %+v", status, s)
	}
	status, s = r.imported("--replace", root, "team/in")
	if status != 0 || s.Sent != 1 || r.read("in/a.txt") != "a" {
		t.Fatalf("replace: %d %+v", status, s)
	}
}

// useDrive makes only one name a drive, as a real account would.
func useDrive(t *testing.T, r *rig, name string) {
	old := openDrive
	openDrive = func(_ context.Context, _ Env, got string) (api.Drive, error) {
		if got != "" && got != name {
			return nil, api.Errorf(api.CodeNotFound, "There is no drive %q.", got)
		}
		return r.drive, nil
	}
	t.Cleanup(func() { openDrive = old })
}

func TestImportWhatCannotGo(t *testing.T) {
	r := newRig(t)
	useDrive(t, r, "team")
	r.write("Docs/x", "x")
	r.write("file", "f")
	r.write("Readme", "theirs")
	bad := "bad\x01"
	if runtime.GOOS == "windows" {
		bad = "bad\x7f" // DEL is a control character that Windows allows.
	}
	root := folder(t, map[string]string{"docs/y": "y", "file/z": "z", "readme": "mine", bad: "b", "locked": "l", "ok": "ok"})
	if err := os.Chmod(filepath.Join(root, "locked"), 0); err != nil {
		t.Fatal(err)
	}
	status, s := r.imported(root)
	wantFailed := 1
	if f, err := os.Open(filepath.Join(root, "locked")); err == nil {
		f.Close()
		wantFailed = 0 // root, or a system without permissions
	}
	if status != ExitFailed || len(s.CaseClash) != 2 || len(s.CannotStore) != 1 || s.CannotStore[0].Path != bad || len(s.Failed) != wantFailed ||
		len(s.Conflicts) != 1 || s.Conflicts[0] != "file" || s.Sent != 2-wantFailed || r.read("ok") != "ok" || r.read("Readme") != "theirs" {
		t.Fatalf("%d %+v", status, s)
	}
	status, out, _ := r.cli("", "import", root)
	if status != ExitFailed || !strings.Contains(out, "Names that differ only in case: 2\n") || !strings.Contains(out, "docs: the drive has Docs") || strings.Contains(out, bad) {
		t.Errorf("%d %q", status, out)
	}

	// A target that would refuse every file is refused once.
	r.expect(4, "", "differs from docs only in case", "import", root, "docs/in")
	r.expect(4, "", "file is a file", "import", root, "file/in")
	r.expect(2, "", "is not a folder", "import", filepath.Join(root, "ok"))
	r.readOnly()
	r.expect(5, "", "read only", "import", root)
}

func TestImportNamesJunctions(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("only Windows has junctions")
	}
	r := newRig(t)
	root := folder(t, map[string]string{"a": "a"})
	elsewhere := folder(t, map[string]string{"b": "b"})
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(root, "joined"), elsewhere).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if status, s := r.imported(root); status != 0 || s.Sent != 1 || len(s.LeftOut) != 1 || s.LeftOut["junctions"] != 1 {
		t.Errorf("%d %+v", status, s)
	}
}

func TestImportStopped(t *testing.T) {
	r := newRig(t)
	root := folder(t, map[string]string{"a": "a"})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var out, errOut strings.Builder
	env := Env{Stdout: &out, Stderr: &errOut, Getenv: func(string) string { return "" }}
	if status := run(ctx, env, []string{"import", root}); status != ExitFailed || !strings.Contains(errOut.String(), "Run the same command again") {
		t.Errorf("%d %q", status, errOut.String())
	}
	if r.seq() != 0 {
		t.Error("something was sent")
	}
}

func TestImportWithoutAnAnswer(t *testing.T) {
	var totals importTotals
	totals.files.Store(20)
	totals.whole.Store(true)
	p := bulk.Progress{Files: 10, NoAnswer: true}
	if line := progressLine(p, &totals, time.Hour); !strings.Contains(line, "does not answer") || strings.Contains(line, "left") {
		t.Errorf("no answer: %q", line)
	}
	p.NoAnswer = false
	if line := progressLine(p, &totals, time.Hour); !strings.HasPrefix(line, "10 of 20 files") || !strings.HasSuffix(line, " left") {
		t.Errorf("back again: %q", line)
	}
}

func TestImportNumbers(t *testing.T) {
	for n, want := range map[int]string{0: "0", 999: "999", 1000: "1,000", 1234567: "1,234,567"} {
		if got := count(n); got != want {
			t.Errorf("count(%d) = %q", n, got)
		}
	}
}
