package store

import "golang.org/x/sys/unix"

// clone makes a copy that takes no room until one of the two changes.
func clone(from, to string) error { return unix.Clonefile(from, to, unix.CLONE_NOFOLLOW) }
