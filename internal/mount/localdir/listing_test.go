package localdir

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/mount/fsys"
)

func TestListingAfterLookupWithUnchangedMtime(t *testing.T) {
	f, dir := newFS(t)
	stamp := time.Now().Add(-time.Hour)
	check(t, os.Chtimes(dir, stamp, stamp))
	if got := names(t, f, fsys.Root, 1); len(got) != 0 {
		t.Fatal(got)
	}

	// Simulate a disk whose directory timestamp hasn't advanced.
	check(t, os.WriteFile(filepath.Join(dir, "added"), nil, 0o600))
	check(t, os.Chtimes(dir, stamp, stamp))
	must(f.Lookup(ctx, fsys.Root, "added"))
	if got := names(t, f, fsys.Root, 1); len(got) != 1 || got[0] != "added" {
		t.Fatalf("listing after successful lookup = %v, want [added]", got)
	}

	// A rebuild can omit a name while its inode and cookie are remembered.
	path := filepath.Join(dir, "added")
	away := filepath.Join(t.TempDir(), "away")
	check(t, os.Rename(path, away))
	stamp = stamp.Add(time.Minute)
	check(t, os.Chtimes(dir, stamp, stamp))
	if got := names(t, f, fsys.Root, 1); len(got) != 0 {
		t.Fatal(got)
	}
	check(t, os.Rename(away, path))
	check(t, os.Chtimes(dir, stamp, stamp))
	must(f.Lookup(ctx, fsys.Root, "added"))
	if got := names(t, f, fsys.Root, 1); len(got) != 1 || got[0] != "added" {
		t.Fatalf("listing after move back = %v, want [added]", got)
	}
}
