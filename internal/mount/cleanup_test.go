package mount

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/bonito-labs/drive/internal/mount/points"
)

func TestCleanupAfterParentLinkRemoved(t *testing.T) {
	old := points.List
	t.Cleanup(func() { points.List = old })
	points.List = func() ([]points.Point, error) { return nil, nil }

	parent, state := t.TempDir(), t.TempDir()
	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(parent, link); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	dir, made, err := prepare(t.Context(), filepath.Join(link, "nested", "drive"), state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	m := Mount{below: below{Dir: dir, Made: made}, state: state, log: t.Errorf}
	m.tidy()
	if _, err := os.Stat(filepath.Join(parent, "nested", "drive")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected mount folder to be removed, stat returned %v", err)
	}
}
