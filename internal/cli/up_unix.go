//go:build unix

package cli

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// detach keeps the server running after the terminal that started it closes.
func detach(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

func waitLock(name string) (*os.File, error) { return lockWith(name, syscall.LOCK_EX) }

// tryLock is waitLock that fails when another process has the lock.
func tryLock(name string) (*os.File, error) { return lockWith(name, syscall.LOCK_EX|syscall.LOCK_NB) }

func lockWith(name string, how int) (*os.File, error) {
	f, err := os.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// isNull tells /dev/null from a terminal.
func isNull(_ *os.File, info os.FileInfo) bool {
	null, err := os.Stat(os.DevNull)
	return err == nil && os.SameFile(info, null)
}

func stopProcess(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) }

func processAlive(pid int) bool { return !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) }
