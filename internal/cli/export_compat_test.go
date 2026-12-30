package cli

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func TestExportGitDateRange(t *testing.T) {
	needGit(t)
	r := newRig(t)
	var want strings.Builder
	for i, when := range []time.Time{
		time.Unix(0, 0).UTC(),
		time.Unix(1<<32-1, 0).In(time.FixedZone("", -3*3600-1800)),
		time.Unix(1<<32, 0).In(time.FixedZone("", 5*3600+2700)),
		time.Date(9998, 12, 31, 23, 59, 59, 0, time.UTC),
	} {
		key := fmt.Sprint(i)
		_, err := r.seed.Commit(t.Context(), api.CommitRequest{
			Key: key, Past: &api.Past{Author: "Ann", Email: "ann@example.com", Time: when},
			Ops: []api.Op{{Kind: api.OpMkdir, Path: key}},
		})
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&want, "%d %s\n", when.Unix(), when.Format("-0700"))
	}
	repo := filepath.Join(t.TempDir(), "repo")
	if status, out, errOut := r.cli("", "export", "--git", repo); status != 0 || !onlyGitProgress(errOut) {
		t.Fatalf("%d %q %q", status, out, errOut)
	}
	if got := gitRun(t, repo, "log", "--reverse", "--format=%ad", "--date=raw"); got != want.String() {
		t.Errorf("got %q, want %q", got, want.String())
	}
	gitRun(t, repo, "fsck", "--strict")
}
