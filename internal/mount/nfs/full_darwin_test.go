package nfs

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/bonito-labs/drive/internal/mount/fsys"
)

// full is a disk that has room for one MiB.
type full struct{ fsys.FS }

func (f full) Write(ctx context.Context, ino fsys.Ino, p []byte, off int64) error {
	if off+int64(len(p)) > 1<<20 {
		return syscall.ENOSPC
	}
	return f.FS.Write(ctx, ino, p, off)
}

// A program that writes and closes a file hears that the disk is full.
func TestFullDisk(t *testing.T) {
	m := newMountOf(t, func(f fsys.FS) fsys.FS { return full{f} })
	data := bytes.Repeat([]byte("0123456789abcdef"), 1<<19)
	f, err := os.Create(filepath.Join(m.dir, "written"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); !errors.Is(err, syscall.ENOSPC) {
		t.Errorf("write and close: %v", err)
	}
	src := filepath.Join(t.TempDir(), "src")
	if err := os.WriteFile(src, data, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("/bin/cp", src, filepath.Join(m.dir, "copied")).CombinedOutput()
	t.Logf("cp: %v %s", err, out) // macOS does not always tell it
}

func (f full) Statfs(context.Context) (fsys.Stat, error) {
	return fsys.Stat{Total: 100 << 30, Free: 1 << 20, Files: 10}, nil
}
