package store

import (
	"os"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsNoSpace(t *testing.T) {
	for _, cause := range []error{windows.ERROR_DISK_FULL, windows.ERROR_HANDLE_DISK_FULL, syscall.ENOSPC} {
		if !noSpace(&os.PathError{Op: "write", Path: applyFile, Err: cause}) {
			t.Errorf("missed disk full error %v", cause)
		}
	}
	if noSpace(windows.ERROR_ACCESS_DENIED) {
		t.Error("access denied reported as disk full")
	}
}
