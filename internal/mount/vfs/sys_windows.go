package vfs

import (
	"os"

	"golang.org/x/sys/windows"
)

const caseless = true

func lockFile(name string) (*os.File, error) {
	return lockOpened(os.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o600))
}

func lockOpened(f *os.File, err error) (*os.File, error) {
	if err != nil {
		return nil, err
	}
	if err := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{}); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func links(os.FileInfo) uint64 { return 1 }

func syncFile(f *os.File) error { return f.Sync() }
