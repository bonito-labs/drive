package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestImportEmptyFolders(t *testing.T) {
	r := newRig(t)
	if n, _, errOut := r.cli("", "mkdir", "original/nested/empty", "original/another"); n != 0 {
		t.Fatal(errOut)
	}
	root := t.TempDir()
	if n, _, errOut := r.cli("", "export", root, "x/original"); n != 0 {
		t.Fatal(errOut)
	}
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	before := r.seq()
	if n, s := r.imported("--dry-run", root, "x/copy"); n != 0 || s.Make != 2 || s.Made != 0 || s.Send != 0 || r.seq() != before {
		t.Fatalf("dry run: %d %+v", n, s)
	}
	if n, s := r.imported(root, "x/copy"); n != 0 || s.Made != 2 || s.Sent != 0 {
		t.Fatalf("import: %d %+v", n, s)
	}
	if e, err := r.seed.Stat(t.Context(), "copy/nested/empty"); err != nil || e.Kind != api.Folder {
		t.Fatalf("empty folder lost: %v %v", e, err)
	}
	if _, err := r.seed.Stat(t.Context(), "copy/.git"); api.CodeOf(err) != api.CodeNotFound {
		t.Fatalf("expected .git to be skipped, got %v", err)
	}
	before = r.seq()
	if n, s := r.imported(root, "x/copy"); n != 0 || s.Make != 0 || r.seq() != before {
		t.Fatalf("repeat: %d %+v", n, s)
	}
}

func TestImportEmptyFolderResumeAfterLostReply(t *testing.T) {
	r := newRig(t)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "nested", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	d := r.drive
	r.drive = interruptedImport{d, cancel}
	var out, stderr strings.Builder
	env := Env{Stdout: &out, Stderr: &stderr, Getenv: func(string) string { return "" }}
	status := run(ctx, env, []string{"import", "--json", root, "x/copy"})
	r.drive = d
	var s importSummary
	if err := json.Unmarshal([]byte(out.String()), &s); err != nil || status != ExitFailed || !s.Stopped || s.Make != 1 || s.Made != 0 {
		t.Fatalf("lost reply: %d %+v %v %s", status, s, err, stderr.String())
	}
	if e, err := r.seed.Stat(t.Context(), "copy/nested/empty"); err != nil || e.Kind != api.Folder {
		t.Fatalf("missing committed folder: %v %v", e, err)
	}
	before := r.seq()
	if n, s := r.imported(root, "x/copy"); n != 0 || s.Make != 0 || s.Made != 0 || r.seq() != before {
		t.Fatalf("resume: %d %+v", n, s)
	}
}

func TestImportEmptyFolderCreatedConcurrently(t *testing.T) {
	r := newRig(t)
	root := t.TempDir()
	for _, name := range []string{"first", "second"} {
		if err := os.Mkdir(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r.drive = &racer{r.drive, 1, func() {
		_, err := r.seed.Commit(t.Context(), api.CommitRequest{
			Key: api.NewKey(),
			Ops: []api.Op{{Kind: api.OpMkdir, Path: "copy/first"}},
		})
		if err != nil {
			t.Fatal(err)
		}
	}}
	if n, s := r.imported(root, "x/copy"); n != 0 || s.Make != 2 || s.Made != 1 {
		t.Fatalf("import: %d %+v", n, s)
	}
}
