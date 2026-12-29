//go:build unix

package vfs

import (
	"os"
	"runtime"
	"syscall"
)

// caseless is whether programs expect names that differ only in case to be the same.
const caseless = runtime.GOOS == "darwin"

func lockFile(name string) (*os.File, error) {
	return lockOpened(os.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o600))
}

func lockOpened(f *os.File, err error) (*os.File, error) {
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// links is how many names a file has.
func links(info os.FileInfo) uint64 { return uint64(info.Sys().(*syscall.Stat_t).Nlink) }

// syncFile avoids os.File.Sync, which on macOS also empties the cache of the
// disk itself and takes a hundred times as long.
func syncFile(f *os.File) error { return syscall.Fsync(int(f.Fd())) }
