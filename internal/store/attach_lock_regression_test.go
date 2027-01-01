package store

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestReadOnlyBackupLock(t *testing.T) {
	name := filepath.Join(t.TempDir(), "lock")
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{syscall.EROFS, true},
		{os.ErrPermission, true},
		{syscall.EIO, false},
		{syscall.ENOSPC, false},
	} {
		err := &os.PathError{Op: "open", Path: name, Err: tc.err}
		if got := readOnlyBackupLock(err); got != tc.want {
			t.Errorf("%v: got %t, want %t", err, got, tc.want)
		}
	}
	if readOnlyBackupLock(os.ErrPermission) {
		t.Error("ignored a lock failure after opening the file")
	}
}

func TestRestoreSourceLockDirectory(t *testing.T) {
	b := backUp(t)
	name := filepath.Join(b.folder, "lock")
	if err := os.Remove(name); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Mkdir(name, 0o700); err != nil {
		t.Fatal(err)
	}
	to := t.TempDir()
	if _, err := Restore(bg, b.folder, to, RestoreOptions{}); err == nil || !strings.Contains(err.Error(), name) {
		t.Fatalf("expected source lock error, got %v", err)
	}
	noDatabase(t, to)
}

func TestRestoreSourceLockReadOnly(t *testing.T) {
	b := backUp(t)
	name := filepath.Join(b.folder, "lock")
	if err := os.WriteFile(name, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(name, 0o400); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(name, 0o600)
	to := t.TempDir()
	if _, err := Restore(bg, b.folder, to, RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	b.restored(t, to)
}

func TestRestoreBusyReadOnlySource(t *testing.T) {
	b := backUp(t)
	name := filepath.Join(b.folder, "lock")
	held, err := lockFile(name)
	must(t, err)
	defer held.Close()
	must(t, os.Chmod(name, 0o400))
	defer os.Chmod(name, 0o600)
	to := t.TempDir()
	if _, err := Restore(bg, b.folder, to, RestoreOptions{}); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("expected busy source, got %v", err)
	}
	noDatabase(t, to)
}
