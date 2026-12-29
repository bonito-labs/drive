// Package fuse mounts an fsys.FS through the Linux kernel's FUSE protocol.
// fsys inode numbers are the node ids and the inode numbers.
package fuse

import (
	"time"

	"github.com/bonito-labs/drive/internal/mount/fsys"
)

// Options configures a mount.
type Options struct {
	FS          fsys.FS
	UID, GID    uint32
	ReadOnly    bool
	Name        string        // shown as the source in df and mount
	AttrTimeout time.Duration // how long the kernel trusts names and attributes; default 1s
	Log         func(format string, args ...any)
}
