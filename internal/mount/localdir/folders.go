package localdir

import (
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/mount/fsys"
)

// openFolder is a folder that lstat keeps open.
type openFolder struct {
	root *os.Root
	attr fsys.Attr // from before it was opened
	used time.Time
}

// in returns a root and a name in it that lead where rel leads from f.root, but
// without opening every folder on the way again. Each name is still looked up
// from the root down, and an open folder only stands in for the one that the
// root would open now. Otherwise the root itself is returned. The caller holds
// mu and asks again for every use.
func (f *FS) in(rel string) (*os.Root, string) {
	// On Windows an open folder would stop others from renaming or removing it.
	if closeBeforeRename {
		return f.root, rel
	}
	at, rest, now := f.root, rel, time.Now()
	for {
		name, more, deeper := strings.Cut(rest, "/")
		if !deeper {
			return at, name
		}
		info, err := at.Lstat(name)
		if err != nil || !info.IsDir() {
			return f.root, rel
		}
		if at = f.enter(at, name, info, now); at == nil {
			return f.root, rel
		}
		rest = more
	}
}

func (f *FS) lstat(rel string) (fs.FileInfo, error) {
	dir, name := f.in(rel)
	return dir.Lstat(name)
}

func (f *FS) openFile(rel string, flag int, perm fs.FileMode) (*os.File, error) {
	dir, name := f.in(rel)
	return dir.OpenFile(name, flag, perm)
}

func (f *FS) chmod(rel string, mode fs.FileMode) error {
	dir, name := f.in(rel)
	return dir.Chmod(name, mode)
}

// both is in for two names, which have to be in one root.
func (f *FS) both(a, b string) (dir *os.Root, x, y string) {
	dir, x = f.in(a)
	if other, y := f.in(b); other == dir {
		return dir, x, y
	}
	return f.root, a, b
}

// enter returns the open folder that info describes, or nil. No other folder can
// get its number while it is open.
func (f *FS) enter(up *os.Root, name string, info fs.FileInfo, now time.Time) *os.Root {
	key, _ := identity(info)
	a := attr(0, info)
	if d := f.folders[key]; d != nil {
		// Any change may be one of who can open it, so it has to be opened again.
		if d.attr == a {
			d.used = now
			return d.root
		}
		d.root.Close()
		delete(f.folders, key)
	}
	root, err := up.OpenRoot(name)
	if err != nil {
		return nil
	}
	// The name may lead elsewhere since info was read.
	if got, err := root.Lstat("."); err != nil || !sameKey(got, info) {
		root.Close()
		return nil
	}
	if len(f.folders) >= maxFolders {
		var oldest fileKey
		var when time.Time
		for k, d := range f.folders {
			if when.IsZero() || d.used.Before(when) {
				oldest, when = k, d.used
			}
		}
		f.folders[oldest].root.Close()
		delete(f.folders, oldest)
	}
	f.folders[key] = &openFolder{root, a, now}
	return root
}
