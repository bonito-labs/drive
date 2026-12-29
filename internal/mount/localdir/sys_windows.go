package localdir

import (
	"io/fs"
	"os"
	"slices"
	"strings"
	"syscall"
	"unicode"

	"github.com/bonito-labs/drive/internal/mount/fsys"
)

const (
	badName           = `\:`
	openFlags         = 0
	noChmod           = true
	closeBeforeRename = true
	needWriteToSync   = true
)

// Root.Lstat and File.Stat both capture the file ID from a handle. Keep the
// snapshot for SameFile, since Windows can reuse a name's creation time.
type fileKey struct{ info fs.FileInfo }

func identity(info fs.FileInfo) (fileKey, uint64) { return fileKey{info}, 1 }

func (k fileKey) same(other fileKey) bool { return sameKey(k.info, other.info) }

func sameKey(a, b fs.FileInfo) bool { return os.SameFile(a, b) }

// FileInfo exposes no numeric ID. Index possible case aliases by parent and
// spelling, then check the file ID before accepting a match. Hard links are
// still not discovered on Windows.
type aliasKey = dname

func (fileKey) index(at dname) aliasKey {
	// Use the smallest rune in each EqualFold class.
	at.name = strings.Map(func(r rune) rune {
		for {
			next := unicode.SimpleFold(r)
			if next <= r {
				return next
			}
			r = next
		}
	}, at.name)
	return at
}

// Windows can distinguish names that EqualFold groups together, such as
// K.bin and the Kelvin sign followed by .bin. Only collisions need a slice.
type aliasIndex struct {
	first map[aliasKey]fsys.Ino
	more  map[aliasKey][]fsys.Ino
}

func newAliasIndex() aliasIndex {
	return aliasIndex{first: make(map[aliasKey]fsys.Ino), more: make(map[aliasKey][]fsys.Ino)}
}

func (f *FS) findAlias(index aliasKey, key fileKey) fsys.Ino {
	first := f.byKey.first[index]
	if first == 0 || f.nodes[first].key.same(key) {
		return first
	}
	for _, ino := range f.byKey.more[index] {
		if f.nodes[ino].key.same(key) {
			return ino
		}
	}
	return 0
}

func (a aliasIndex) add(index aliasKey, ino fsys.Ino) {
	if first := a.first[index]; first == 0 {
		a.first[index] = ino
	} else if first != ino && !slices.Contains(a.more[index], ino) {
		a.more[index] = append(a.more[index], ino)
	}
}

func (a aliasIndex) drop(index aliasKey, ino fsys.Ino) {
	more := a.more[index]
	if a.first[index] == ino {
		if len(more) == 0 {
			delete(a.first, index)
			return
		}
		a.first[index] = more[len(more)-1]
		more = more[:len(more)-1]
	} else if i := slices.Index(more, ino); i >= 0 {
		more = slices.Delete(more, i, i+1)
	}
	if len(more) == 0 {
		delete(a.more, index)
	} else {
		a.more[index] = more
	}
}

func fill(a *fsys.Attr, info fs.FileInfo) {
	a.Nlink = 1
	a.Used = a.Size
	a.Changed = info.ModTime()
}

func fsync(f *os.File) error { return syscall.Fsync(syscall.Handle(f.Fd())) }

func syncDir(*os.File) error { return nil }

func statfs(string) (fsys.Stat, error) {
	return fsys.Stat{Total: 1 << 40, Free: 1 << 39, Files: 1 << 20}, nil
}

func portable(e syscall.Errno) syscall.Errno {
	switch e {
	case 2, 3:
		return syscall.ENOENT
	case 5, 19, 32, 33, 1314:
		return syscall.EACCES
	case 80, 183:
		return syscall.EEXIST
	case 39, 112:
		return syscall.ENOSPC
	case 87, 123:
		return syscall.EINVAL
	case 145:
		return syscall.ENOTEMPTY
	case 206:
		return syscall.ENAMETOOLONG
	case 267:
		return syscall.ENOTDIR
	}
	// Numbers from here up are the ones Go invents for the unix names.
	if e >= 1<<29 {
		return e
	}
	return syscall.EIO
}
