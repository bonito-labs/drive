//go:build !windows

// Package privatefile creates owner-only files and directories for the server.
package privatefile

import (
	"fmt"
	"os"
	"path/filepath"
)

// CreateTemp creates a private file beside path for an atomic rename.
func CreateTemp(path string) (*os.File, error) {
	return os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
}

// Mkdir prepares the certificate cache.
func Mkdir(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	return os.Chmod(path, 0o700)
}

func CheckFile(path string) error  { return check(path, 0o777, 0o600) }
func CheckCache(path string) error { return check(path, 0o077, 0) }

func check(path string, mask, want os.FileMode) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if got := info.Mode().Perm(); got&mask != want {
		return fmt.Errorf("%s has permissions %04o", path, got)
	}
	return nil
}
