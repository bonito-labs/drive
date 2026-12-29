package localdir

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/bonito-labs/drive/internal/mount/fsys"
)

func born(t *testing.T, path string, at syscall.Filetime) {
	t.Helper()
	p, err := syscall.UTF16PtrFromString(path)
	check(t, err)
	h, err := syscall.CreateFile(p, syscall.FILE_WRITE_ATTRIBUTES,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	check(t, err)
	defer syscall.CloseHandle(h)
	check(t, syscall.SetFileTime(h, &at, nil, nil))
}

func TestWindowsSameTimeReplacement(t *testing.T) {
	for _, name := range []string{"Draft.bin", "DRAFT.BIN"} {
		t.Run(name, func(t *testing.T) {
			f, dir := newFS(t)
			at := syscall.NsecToFiletime(1e18)
			old := file(t, f, fsys.Root, "Draft.bin", "old")
			born(t, filepath.Join(dir, "Draft.bin"), at)
			check(t, os.Rename(filepath.Join(dir, "Draft.bin"), filepath.Join(dir, "kept")))
			check(t, os.WriteFile(filepath.Join(dir, name), []byte("new"), 0o644))
			born(t, filepath.Join(dir, name), at)

			got := must(f.Lookup(ctx, fsys.Root, name))
			if got.Ino == old.Ino || content(t, f, got.Ino) != "new" {
				t.Fatalf("replacement took inode %d of the old file", got.Ino)
			}
			kept := must(f.Lookup(ctx, fsys.Root, "kept"))
			if kept.Ino == got.Ino || content(t, f, kept.Ino) != "old" {
				t.Fatal("moved file", kept, got)
			}
		})
	}
}

func TestWindowsFoldedNamesStayApart(t *testing.T) {
	f, dir := newFS(t)
	at := syscall.NsecToFiletime(1e18)
	// EqualFold groups K with the Kelvin sign; NTFS does not.
	names := []string{"K.bin", "K.bin"}
	for _, name := range names {
		check(t, os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644))
		born(t, filepath.Join(dir, name), at)
	}
	a := must(f.Lookup(ctx, fsys.Root, names[0]))
	b := must(f.Lookup(ctx, fsys.Root, names[1]))
	if a.Ino == b.Ino || content(t, f, a.Ino) != names[0] || content(t, f, b.Ino) != names[1] {
		t.Fatal(a, b)
	}
	check(t, f.Rename(ctx, fsys.Root, names[0], fsys.Root, "moved", false))
	if got := must(f.Lookup(ctx, fsys.Root, "moved")); got.Ino != a.Ino {
		t.Fatal("rename changed the inode", got, a)
	}
	if got := must(f.Lookup(ctx, fsys.Root, names[1])); got.Ino != b.Ino {
		t.Fatal(got, b)
	}
}
