package vfs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCacheRemoveWhileHeld(t *testing.T) {
	c := newFiles(t.TempDir())
	defer c.close()
	file, release, err := c.create("held")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("abc"); err != nil {
		release()
		t.Fatal(err)
	}
	name := filepath.Base(file.Name())
	other, done, err := c.open(name)
	if err != nil {
		release()
		t.Fatal(err)
	}
	c.remove(name)
	if _, closeAgain, err := c.open(name); err == nil {
		closeAgain()
		t.Error("reopened a removed cache file")
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Error(err)
	}
	release()
	var buf [3]byte
	_, err = other.ReadAt(buf[:], 0)
	done()
	if err != nil || string(buf[:]) != "abc" {
		t.Fatalf("held read = %q, %v", buf, err)
	}
	if _, err := os.Stat(file.Name()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("after release, stat = %v", err)
	}
}

func TestCacheRemovedPathReused(t *testing.T) {
	c := newFiles(t.TempDir())
	defer c.close()
	file, release, err := c.create("held")
	if err != nil {
		t.Fatal(err)
	}
	path := file.Name()
	if err := os.Remove(path); err != nil {
		release()
		t.Skipf("cannot unlink open file: %v", err)
	}
	c.remove(filepath.Base(path))
	err = os.WriteFile(path, []byte("new"), 0o600)
	release()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "new" {
		t.Fatalf("replacement = %q, %v", got, err)
	}
}
