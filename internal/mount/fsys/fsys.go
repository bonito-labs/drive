// Package fsys is the file system a mount serves: inode numbers in, attributes
// and bytes out. The NFS and FUSE servers speak only this interface.
package fsys

import (
	"context"
	"time"
)

// Ino names a file or folder. Numbers are never reused.
type Ino uint64

const (
	// Root is the top folder of every file system.
	Root Ino = 1
	// LocalBit marks files that live only on this machine.
	LocalBit Ino = 1 << 62
)

// Type tells what an inode is.
type Type uint8

const (
	File Type = iota + 1
	Folder
	Symlink
)

// Attr describes one inode.
type Attr struct {
	Ino     Ino
	Type    Type
	Mode    uint32 // permission bits only
	Nlink   uint32
	Size    int64
	Used    int64 // bytes on this machine or the drive, for du
	ModTime time.Time
	Changed time.Time // moves forward on every change, also when ModTime does not
	Swapped time.Time // when the content was last replaced from elsewhere
}

// SetAttr changes what is not nil. A size cuts or extends the file.
type SetAttr struct {
	Mode    *uint32
	Size    *int64
	ModTime *time.Time
}

// DirEntry is one name in a folder. Cookie continues a listing after it, also
// when names are added or removed in between.
type DirEntry struct {
	Name   string
	Cookie uint64
	Attr   Attr
}

// Stat describes the whole file system, in bytes.
type Stat struct {
	Total, Free uint64
	Files       uint64
}

// FirstCookie is above the cookies a server uses itself for "." and "..".
const FirstCookie = 16

// FS is safe for concurrent use. Errors are syscall.Errno values: ENOENT,
// EEXIST, ENOTEMPTY, ENOTDIR, EISDIR, EROFS, EACCES, EINVAL, ENAMETOOLONG,
// ENOSPC, EIO, ENOTSUP, EXDEV, ESTALE for an inode that is gone, and EAGAIN
// when the bytes are still on their way and the same call should be repeated.
type FS interface {
	Getattr(ctx context.Context, ino Ino) (Attr, error)
	Setattr(ctx context.Context, ino Ino, set SetAttr) (Attr, error)

	Lookup(ctx context.Context, dir Ino, name string) (Attr, error)
	// Parent is the folder an inode is in. The root is its own parent.
	Parent(ctx context.Context, ino Ino) (Ino, error)
	// Readdir returns at most limit names after a cookie, 0 for the start, and
	// whether that was the end. It never returns "." or "..".
	Readdir(ctx context.Context, dir Ino, after uint64, limit int) ([]DirEntry, bool, error)

	// Create makes an empty file. If the name is taken by a file it returns
	// EEXIST when exclusive, and that file as it is when not.
	Create(ctx context.Context, dir Ino, name string, mode uint32, exclusive bool) (Attr, error)
	Mkdir(ctx context.Context, dir Ino, name string, mode uint32) (Attr, error)
	Symlink(ctx context.Context, dir Ino, name, target string) (Attr, error)
	Readlink(ctx context.Context, ino Ino) (string, error)
	Link(ctx context.Context, ino, dir Ino, name string) (Attr, error)
	Remove(ctx context.Context, dir Ino, name string) error
	Rmdir(ctx context.Context, dir Ino, name string) error
	// Rename replaces a file or empty folder at the new name unless noReplace.
	Rename(ctx context.Context, dir Ino, name string, toDir Ino, toName string, noReplace bool) error

	// Read fills p from off and reports whether it reached the end of the file.
	Read(ctx context.Context, ino Ino, p []byte, off int64) (n int, eof bool, err error)
	// ReadAttr is Getattr for the answer to a read. It returns EAGAIN when the
	// bytes were of older content than the file has by now, and Getattr was not
	// called since: whoever hears of the new size then must drop those bytes.
	ReadAttr(ctx context.Context, ino Ino) (Attr, error)
	Write(ctx context.Context, ino Ino, p []byte, off int64) error
	// Sync makes earlier writes survive a crash. It is also the sign that a
	// program finished saving: NFS clients send COMMIT on close and fsync.
	Sync(ctx context.Context, ino Ino) error

	// Open and Release bracket every open file. Only FUSE knows about opens, so
	// nothing may depend on them. Release of a writer means the save is complete.
	Open(ctx context.Context, ino Ino, write bool) error
	Release(ctx context.Context, ino Ino, write bool)

	Statfs(ctx context.Context) (Stat, error)
}

// Event tells a server that something changed other than through it, so that it
// can drop what the kernel cached. Name is empty when Ino itself changed.
type Event struct {
	Ino    Ino
	Parent Ino
	Name   string
}
