package store

import (
	"errors"
	"os"
	"syscall"
)

// syncEarly hands a file or folder to the drive but does not wait until the
// drive has emptied its own cache, which takes most of the time on macOS. The
// F_FULLFSYNC of any later database commit does that for the whole drive.
func syncEarly(name *os.File) error {
	if noSync {
		return nil
	}
	for {
		if err := syscall.Fsync(int(name.Fd())); !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

func sameDevice(a, b string) bool {
	var x, y syscall.Stat_t
	return syscall.Stat(a, &x) == nil && syscall.Stat(b, &y) == nil && x.Dev == y.Dev
}
