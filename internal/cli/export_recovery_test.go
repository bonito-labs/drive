package cli

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestExportGitWiderViewRecovery(t *testing.T) {
	needGit(t)
	r := newRig(t)
	r.write("outside", "first")
	r.write("docs/inside", "second")
	owner := r.drive
	r.drive = r.mem.Open(apitest.Grant{Actor: api.Actor{User: "u9", Name: "Sam"}, Prefix: "docs"})
	dir := filepath.Join(t.TempDir(), "copy")
	if n, _, err := r.cli("", "export", "--git", dir); n != 0 {
		t.Fatal(err)
	}
	tip := gitRun(t, dir, "rev-parse", "main")
	r.write("docs/inside", "third")
	r.drive = owner
	n, _, err := r.cli("", "export", "--git", dir)
	if n != ExitFailed || !strings.Contains(err, "fresh Git export") || !strings.Contains(err, "new folder") || gitRun(t, dir, "rev-parse", "main") != tip {
		t.Fatalf("older export: %d %q", n, err)
	}
	fresh := filepath.Join(t.TempDir(), "fresh")
	if n, _, err := r.cli("", "export", "--git", fresh); n != 0 || gitRun(t, fresh, "show", "main:outside") != "first" || gitRun(t, fresh, "show", "main:docs/inside") != "third" {
		t.Fatalf("fresh export: %d %q", n, err)
	}
}
