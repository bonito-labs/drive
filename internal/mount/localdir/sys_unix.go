//go:build unix

package localdir

import (
	"io/fs"
	"os"
	"syscall"

	"github.com/bonito-labs/drive/internal/mount/fsys"
)

const (
	badName           = ""
	openFlags         = syscall.O_NOFOLLOW | syscall.O_NONBLOCK
	noChmod           = false
	closeBeforeRename = false
	needWriteToSync   = false
)

type fileKey struct{ dev, ino uint64 }
type aliasKey = fileKey
type aliasIndex map[aliasKey]fsys.Ino

func newAliasIndex() aliasIndex { return make(aliasIndex) }

func (f *FS) findAlias(index aliasKey, _ fileKey) fsys.Ino { return f.byKey[index] }

func (a aliasIndex) add(index aliasKey, ino fsys.Ino) { a[index] = ino }

func (a aliasIndex) drop(index aliasKey, ino fsys.Ino) {
	if a[index] == ino {
		delete(a, index)
	}
}

func (k fileKey) index(dname) aliasKey { return k }

func (k fileKey) same(other fileKey) bool { return k == other }

func identity(info fs.FileInfo) (fileKey, uint64) {
	st := info.Sys().(*syscall.Stat_t)
	return fileKey{uint64(st.Dev), uint64(st.Ino)}, uint64(st.Nlink)
}

func sameKey(a, b fs.FileInfo) bool {
	x, _ := identity(a)
	y, _ := identity(b)
	return x == y
}

func fill(a *fsys.Attr, info fs.FileInfo) {
	st := info.Sys().(*syscall.Stat_t)
	a.Nlink = uint32(st.Nlink)
	a.Used = int64(st.Blocks) * 512
	a.Changed = changed(st)
}

// Not os.File.Sync, which asks darwin to flush the drive's own cache: far slower.
func fsync(f *os.File) error { return syscall.Fsync(int(f.Fd())) }

func syncDir(d *os.File) error { return fsync(d) }

func statfs(dir string) (fsys.Stat, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return fsys.Stat{}, err
	}
	size := uint64(st.Bsize)
	return fsys.Stat{Total: uint64(st.Blocks) * size, Free: uint64(st.Bavail) * size, Files: uint64(st.Files)}, nil
}

func portable(e syscall.Errno) syscall.Errno {
	switch e {
	case syscall.EPERM:
		return syscall.EACCES
	case syscall.EDQUOT:
		return syscall.ENOSPC
	case syscall.ELOOP:
		return syscall.EINVAL
	}
	return e
}
