//go:build unix

package config

import (
	"errors"
	"os"
	"syscall"
)

// hold takes a lock that the system ends with this process. busy means that
// another one has it.
func hold(f *os.File) (busy bool, err error) {
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	return errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EINTR), err
}
