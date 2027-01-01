package vfs

import (
	"errors"
	"syscall"
	"testing"

	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/fsys"
)

func TestRenameNoReplaceDuringCopyOut(t *testing.T) {
	t.Parallel()
	a := newRig(t, apitest.NewMem("team"), "ada")
	a.do(a.save("report", "source"))
	a.flush()
	a.do(a.mkdir("node_modules"))
	dir, err := a.walk("node_modules")
	a.do(err)
	ino, err := a.walk("report")
	a.do(err)

	// Pause the copy after the initial destination lookup.
	a.fs.mu.Lock()
	n := a.fs.nodes[ino]
	a.fs.mu.Unlock()
	done := make(chan error, 1)
	func() {
		n.io.Lock()
		defer n.io.Unlock()
		go func() { done <- a.fs.Rename(bg, fsys.Root, "report", dir, "report", true) }()
		a.waitFor("temporary file", func() bool {
			entries, _, err := a.fs.local.Readdir(bg, dir, 0, 10)
			a.do(err)
			return len(entries) != 0
		})
		a.do(a.save("node_modules/report", "concurrent"))
	}()
	if err := <-done; !errors.Is(err, syscall.EEXIST) {
		t.Fatalf("rename: got %v, want EEXIST", err)
	}
	for path, want := range map[string]string{"report": "source", "node_modules/report": "concurrent"} {
		got, err := a.read(path)
		a.do(err)
		if got != want {
			t.Errorf("%s: got %q, want %q", path, got, want)
		}
	}
}
