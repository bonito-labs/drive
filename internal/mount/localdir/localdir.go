// Package localdir serves a real folder as a fsys.FS, for names that stay on
// this machine.
package localdir

import (
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bonito-labs/drive/internal/mount/fsys"
)

const (
	// Together these are how many files may be open without a use for them now.
	maxHandles = 224
	maxFolders = 32
	handleIdle = 30 * time.Second
	maxLists   = 8
	listAge    = 2 * time.Second
	// A folder mtime this close to the listing may not move on the next change.
	mtimeGrain = 50 * time.Millisecond
)

type dname struct {
	dir  fsys.Ino
	name string
}

// The cookie belongs to the name, not the file: two links of one file differ,
// and a file replaced under a name keeps the name's place in a listing.
type dent struct {
	ino    fsys.Ino
	cookie uint64
}

type node struct {
	at   dname
	more []dname // further hard links
	key  fileKey
	typ  fsys.Type
}

type handle struct {
	r, w       *os.File
	refs, pins int
	used       time.Time
}

func (h *handle) file() *os.File {
	if h.w != nil {
		return h.w
	}
	return h.r
}

func (h *handle) close() {
	for _, f := range []*os.File{h.r, h.w} {
		if f != nil {
			f.Close()
		}
	}
}

type listed struct {
	name   string
	cookie uint64
}

type listing struct {
	mtime, built time.Time
	ents         []listed
}

// FS is a fsys.FS over one folder. All access goes through an os.Root, so that
// no symlink leads outside it.
type FS struct {
	dir  string
	root *os.Root

	mu      sync.Mutex
	closed  bool
	stop    chan struct{} // nil when no sweep is running
	next    uint64
	nodes   map[fsys.Ino]*node
	dents   map[dname]dent
	byKey   aliasIndex
	handles map[fsys.Ino]*handle
	lists   map[fsys.Ino]*listing
	folders map[fileKey]*openFolder
}

var _ fsys.FS = (*FS)(nil)

// New serves dir, making it if needed.
func New(dir string) (*FS, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, errno(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, errno(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, errno(err)
	}
	f := &FS{
		dir: dir, root: root, next: fsys.FirstCookie,
		nodes:   map[fsys.Ino]*node{fsys.Root: {at: dname{dir: fsys.Root}, typ: fsys.Folder}},
		dents:   map[dname]dent{},
		byKey:   newAliasIndex(),
		handles: map[fsys.Ino]*handle{},
		lists:   map[fsys.Ino]*listing{},
		folders: map[fileKey]*openFolder{},
	}
	return f, nil
}

// Close closes every file the FS holds.
func (f *FS) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return nil
	}
	f.closed = true
	if f.stop != nil {
		close(f.stop)
		f.stop = nil
	}
	for _, h := range f.handles {
		h.close()
	}
	clear(f.handles)
	for _, d := range f.folders {
		d.root.Close()
	}
	clear(f.folders)
	return errno(f.root.Close())
}

// startSweep runs a single sweeper while either cache has entries.
// The caller holds mu, as does the sweeper when it decides to stop.
func (f *FS) startSweep() {
	if f.stop == nil && !f.closed {
		f.stop = make(chan struct{})
		go f.sweep(f.stop)
	}
}

func (f *FS) sweep(stop <-chan struct{}) {
	tick := time.NewTicker(listAge)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			return
		case now := <-tick.C:
			f.mu.Lock()
			for key, d := range f.folders {
				if now.Sub(d.used) > handleIdle {
					d.root.Close()
					delete(f.folders, key)
				}
			}
			for ino, h := range f.handles {
				if h.refs == 0 && h.pins == 0 && now.Sub(h.used) > handleIdle {
					h.close()
					delete(f.handles, ino)
				}
			}
			for ino, l := range f.lists {
				if now.Sub(l.built) > listAge {
					delete(f.lists, ino)
				}
			}
			if len(f.handles) == 0 && len(f.lists) == 0 {
				f.stop = nil
				f.mu.Unlock()
				return
			}
			f.mu.Unlock()
		}
	}
}

// Path is where an inode is on disk.
func (f *FS) Path(ino fsys.Ino) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rel, _, err := f.stat(ino)
	if err != nil {
		return "", err
	}
	return filepath.Join(f.dir, rel), nil
}

func join(dir, name string) string {
	if dir == "." {
		return name
	}
	return dir + "/" + name
}

func checkName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00"+badName) {
		return syscall.EINVAL
	}
	return nil
}

func (f *FS) rel(ino fsys.Ino) (string, bool) {
	var parts []string
	for ino != fsys.Root {
		n := f.nodes[ino]
		if n == nil || len(parts) > 4096 {
			return "", false
		}
		parts = append(parts, n.at.name)
		ino = n.at.dir
	}
	if len(parts) == 0 {
		return ".", true
	}
	slices.Reverse(parts)
	return strings.Join(parts, "/"), true
}

// stat finds an inode on disk. A name that no longer leads to it is forgotten.
func (f *FS) stat(ino fsys.Ino) (string, fs.FileInfo, error) {
	for {
		n := f.nodes[ino]
		if n == nil {
			return "", nil, syscall.ESTALE
		}
		rel, ok := f.rel(ino)
		if !ok {
			f.drop(n.at)
			continue
		}
		info, err := f.lstat(rel)
		if err != nil {
			// An error without a number is the root refusing a link that leads out.
			var num syscall.Errno
			if e := errno(err); e != syscall.ENOENT && e != syscall.ENOTDIR && errors.As(err, &num) {
				return "", nil, e
			}
			f.drop(n.at)
			if ino == fsys.Root {
				return "", nil, syscall.ESTALE
			}
			continue
		}
		if ino != fsys.Root {
			if key, _ := identity(info); !key.same(n.key) || typeOf(info) != n.typ {
				// A replacement may have a different spelling on disk.
				f.bind(n.at, info, false)
				continue
			}
		}
		return rel, info, nil
	}
}

func (f *FS) folder(ino fsys.Ino) (string, fs.FileInfo, error) {
	rel, info, err := f.stat(ino)
	if err == nil && !info.IsDir() {
		err = syscall.ENOTDIR
	}
	return rel, info, err
}

// child resolves a name in a folder. info is nil when the name is free.
func (f *FS) child(dir fsys.Ino, name string) (rel string, info fs.FileInfo, err error) {
	if err := checkName(name); err != nil {
		return "", nil, err
	}
	rel, _, err = f.folder(dir)
	if err != nil {
		return "", nil, err
	}
	rel = join(rel, name)
	info, err = f.lstat(rel)
	if err != nil {
		if e := errno(err); e != syscall.ENOENT {
			return "", nil, e
		}
		return rel, nil, nil
	}
	return rel, info, nil
}

// setName keeps the alias index in step with a node's primary name.
func (f *FS) setName(ino fsys.Ino, at dname) {
	n := f.nodes[ino]
	old, next := n.key.index(n.at), n.key.index(at)
	if old != next {
		f.byKey.drop(old, ino)
		f.byKey.add(next, ino)
	}
	n.at = at
}

// drop forgets one name. A file without names is gone; its handle may live on.
func (f *FS) drop(at dname) {
	d, ok := f.dents[at]
	if !ok {
		return
	}
	delete(f.dents, at)
	delete(f.lists, at.dir)
	n := f.nodes[d.ino]
	if n == nil {
		return
	}
	if n.at == at {
		if len(n.more) == 0 {
			delete(f.nodes, d.ino)
			delete(f.lists, d.ino)
			f.byKey.drop(n.key.index(at), d.ino)
			return
		}
		f.setName(d.ino, n.more[0])
		n.more = n.more[1:]
		return
	}
	n.more = slices.DeleteFunc(n.more, func(o dname) bool { return o == at })
}

func (l *listing) search(cookie uint64) (int, bool) {
	return slices.BinarySearchFunc(l.ents, cookie, func(e listed, c uint64) int {
		return cmp.Compare(e.cookie, c)
	})
}

// bind gives the inode of a name seen on disk. canonical says that the name is
// spelled as the disk has it.
func (f *FS) bind(at dname, info fs.FileInfo, canonical bool) dent {
	key, nlink := identity(info)
	typ := typeOf(info)
	d, known := f.dents[at]
	// A lookup can discover a new or returning name before the mtime changes.
	if l := f.lists[at.dir]; !canonical && l != nil {
		if _, present := l.search(d.cookie); !known || !present {
			delete(f.lists, at.dir)
		}
	}
	if known {
		if n := f.nodes[d.ino]; n != nil && n.typ == typ && n.key.same(key) {
			return d
		}
		f.drop(at)
	}
	cookie := d.cookie
	index := key.index(at)
	ino := f.findAlias(index, key)
	if n := f.nodes[ino]; n != nil && n.typ == typ {
		old := n.at
		// The same file under another spelling on a case-blind disk.
		if (typ == fsys.Folder || nlink == 1) && old.dir == at.dir && old != at && strings.EqualFold(old.name, at.name) {
			od := f.dents[old]
			if !canonical {
				return od
			}
			delete(f.dents, old)
			n.at, f.dents[at] = at, od
			return od
		}
		if typ != fsys.Folder && nlink > 1 && f.holds(old, key) {
			if !known {
				f.next++
				cookie = f.next
			}
			n.more = append(n.more, at)
			d = dent{ino, cookie}
			f.dents[at] = d
			return d
		}
	}
	f.next++
	ino = fsys.LocalBit + fsys.Ino(f.next)
	if !known {
		cookie = f.next
	}
	f.nodes[ino] = &node{at: at, key: key, typ: typ}
	f.byKey.add(index, ino)
	d = dent{ino, cookie}
	f.dents[at] = d
	return d
}

func (f *FS) holds(at dname, key fileKey) bool {
	rel, ok := f.rel(at.dir)
	if !ok {
		return false
	}
	info, err := f.lstat(join(rel, at.name))
	if err != nil {
		return false
	}
	got, _ := identity(info)
	return got.same(key)
}

// fresh binds a name this FS just made, which is a new file whatever the disk
// says its number is.
func (f *FS) fresh(dir fsys.Ino, name, rel string) (fsys.Attr, error) {
	info, err := f.lstat(rel)
	if err != nil {
		return fsys.Attr{}, errno(err)
	}
	at := dname{dir, name}
	f.drop(at)
	delete(f.lists, dir)
	return attr(f.bind(at, info, true).ino, info), nil
}

func typeOf(info fs.FileInfo) fsys.Type {
	switch {
	case info.IsDir():
		return fsys.Folder
	case info.Mode()&fs.ModeSymlink != 0:
		return fsys.Symlink
	}
	return fsys.File
}

func attr(ino fsys.Ino, info fs.FileInfo) fsys.Attr {
	a := fsys.Attr{
		Ino: ino, Type: typeOf(info), Mode: uint32(info.Mode().Perm()),
		Size: info.Size(), ModTime: info.ModTime(),
	}
	fill(&a, info)
	return a
}

func (f *FS) ReadAttr(ctx context.Context, ino fsys.Ino) (fsys.Attr, error) {
	return f.Getattr(ctx, ino)
}

func (f *FS) Getattr(_ context.Context, ino fsys.Ino) (fsys.Attr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.getattr(ino)
}

func (f *FS) getattr(ino fsys.Ino) (fsys.Attr, error) {
	_, info, err := f.stat(ino)
	if err == nil {
		return attr(ino, info), nil
	}
	h := f.handles[ino]
	if err != syscall.ESTALE || h == nil {
		return fsys.Attr{}, err
	}
	if info, err = h.file().Stat(); err != nil {
		return fsys.Attr{}, errno(err)
	}
	a := attr(ino, info)
	a.Nlink = 0
	return a, nil
}

func (f *FS) Setattr(_ context.Context, ino fsys.Ino, set fsys.SetAttr) (fsys.Attr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rel, info, err := f.stat(ino)
	gone := err == syscall.ESTALE && f.handles[ino] != nil
	if err != nil && !gone {
		return fsys.Attr{}, err
	}
	if set.Size != nil {
		if *set.Size < 0 {
			return fsys.Attr{}, syscall.EINVAL
		}
		h, err := f.acquire(ino, true)
		if err != nil {
			return fsys.Attr{}, err
		}
		h.refs--
		if err := h.w.Truncate(*set.Size); err != nil {
			return fsys.Attr{}, errno(err)
		}
	}
	// Both calls below follow links, and a link has no mode or time to set.
	if !gone && typeOf(info) != fsys.Symlink {
		if set.Mode != nil {
			if err := f.chmod(rel, fs.FileMode(*set.Mode&0o777)); err != nil {
				return fsys.Attr{}, errno(err)
			}
		}
		if set.ModTime != nil {
			dir, name := f.in(rel)
			if err := dir.Chtimes(name, time.Time{}, *set.ModTime); err != nil {
				return fsys.Attr{}, errno(err)
			}
		}
	} else if gone && set.Mode != nil {
		if err := f.handles[ino].file().Chmod(fs.FileMode(*set.Mode & 0o777)); err != nil {
			return fsys.Attr{}, errno(err)
		}
	}
	return f.getattr(ino)
}

func (f *FS) Lookup(_ context.Context, dir fsys.Ino, name string) (fsys.Attr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, info, err := f.child(dir, name)
	if err != nil {
		return fsys.Attr{}, err
	}
	if info == nil {
		f.drop(dname{dir, name})
		return fsys.Attr{}, syscall.ENOENT
	}
	return attr(f.bind(dname{dir, name}, info, false).ino, info), nil
}

func (f *FS) Parent(_ context.Context, ino fsys.Ino) (fsys.Ino, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, _, err := f.stat(ino); err != nil {
		return 0, err
	}
	return f.nodes[ino].at.dir, nil
}

func (f *FS) Readdir(ctx context.Context, dir fsys.Ino, after uint64, limit int) ([]fsys.DirEntry, bool, error) {
	if limit <= 0 {
		return nil, false, syscall.EINVAL
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	rel, info, err := f.folder(dir)
	if err != nil {
		return nil, false, err
	}
	up, name := f.in(rel)
	sub, err := up.OpenRoot(name)
	if err != nil {
		return nil, false, errno(err)
	}
	defer sub.Close()

	var seen map[string]fs.FileInfo
	l := f.lists[dir]
	if l == nil || !l.mtime.Equal(info.ModTime()) || l.built.Sub(l.mtime) < mtimeGrain || time.Since(l.built) > listAge {
		if l, seen, err = f.list(sub, dir); err != nil {
			return nil, false, err
		}
		l.mtime = info.ModTime()
		if len(f.lists) >= maxLists {
			clear(f.lists)
		}
		f.lists[dir] = l
		f.startSweep()
	}
	i, found := l.search(after)
	if found {
		i++
	}
	out := make([]fsys.DirEntry, 0, min(limit, len(l.ents)-i))
	for ; i < len(l.ents) && len(out) < limit; i++ {
		e := l.ents[i]
		child := seen[e.name]
		if child == nil {
			if child, err = sub.Lstat(e.name); err != nil {
				if errno(err) == syscall.ENOENT {
					f.drop(dname{dir, e.name})
					continue
				}
				return nil, false, errno(err)
			}
		}
		d := f.bind(dname{dir, e.name}, child, true)
		out = append(out, fsys.DirEntry{Name: e.name, Cookie: e.cookie, Attr: attr(d.ino, child)})
	}
	return out, i >= len(l.ents), nil
}

// list reads the names of a folder, sorted by cookie, and returns what it had to
// stat on the way.
func (f *FS) list(sub *os.Root, dir fsys.Ino) (*listing, map[string]fs.FileInfo, error) {
	built := time.Now()
	d, err := sub.Open(".")
	if err != nil {
		return nil, nil, errno(err)
	}
	defer d.Close()
	names, err := d.Readdirnames(-1)
	if err != nil {
		return nil, nil, errno(err)
	}
	seen := map[string]fs.FileInfo{}
	ents := make([]listed, 0, len(names))
	for _, name := range names {
		at := dname{dir, name}
		e, ok := f.dents[at]
		if !ok {
			info, err := sub.Lstat(name)
			if err != nil {
				continue
			}
			seen[name] = info
			e = f.bind(at, info, true)
		}
		ents = append(ents, listed{name, e.cookie})
	}
	slices.SortFunc(ents, func(a, b listed) int {
		if a.cookie < b.cookie {
			return -1
		}
		return 1
	})
	return &listing{built: built, ents: ents}, seen, nil
}

func (f *FS) Create(_ context.Context, dir fsys.Ino, name string, mode uint32, exclusive bool) (fsys.Attr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rel, info, err := f.child(dir, name)
	if err != nil {
		return fsys.Attr{}, err
	}
	if info != nil {
		switch {
		case exclusive || typeOf(info) == fsys.Symlink:
			return fsys.Attr{}, syscall.EEXIST
		case info.IsDir():
			return fsys.Attr{}, syscall.EISDIR
		}
		return attr(f.bind(dname{dir, name}, info, false).ino, info), nil
	}
	perm := fs.FileMode(mode&0o777) | 0o600
	file, err := f.openFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return fsys.Attr{}, errno(err)
	}
	// The umask must not take away what was asked for.
	err = file.Chmod(perm)
	file.Close()
	if err != nil && !noChmod {
		return fsys.Attr{}, errno(err)
	}
	return f.fresh(dir, name, rel)
}

func (f *FS) Mkdir(_ context.Context, dir fsys.Ino, name string, mode uint32) (fsys.Attr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rel, info, err := f.child(dir, name)
	if err == nil && info != nil {
		err = syscall.EEXIST
	}
	if err != nil {
		return fsys.Attr{}, err
	}
	perm := fs.FileMode(mode&0o777) | 0o700
	up, last := f.in(rel)
	if err := up.Mkdir(last, perm); err != nil {
		return fsys.Attr{}, errno(err)
	}
	if err := f.chmod(rel, perm); err != nil && !noChmod {
		return fsys.Attr{}, errno(err)
	}
	return f.fresh(dir, name, rel)
}

func (f *FS) Symlink(_ context.Context, dir fsys.Ino, name, target string) (fsys.Attr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rel, info, err := f.child(dir, name)
	if err == nil && info != nil {
		err = syscall.EEXIST
	}
	if err != nil {
		return fsys.Attr{}, err
	}
	up, last := f.in(rel)
	if err := up.Symlink(target, last); err != nil {
		return fsys.Attr{}, errno(err)
	}
	return f.fresh(dir, name, rel)
}

func (f *FS) Readlink(_ context.Context, ino fsys.Ino) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rel, info, err := f.stat(ino)
	if err != nil {
		return "", err
	}
	if typeOf(info) != fsys.Symlink {
		return "", syscall.EINVAL
	}
	up, name := f.in(rel)
	target, err := up.Readlink(name)
	return target, errno(err)
}

func (f *FS) Link(_ context.Context, ino, dir fsys.Ino, name string) (fsys.Attr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	old, info, err := f.stat(ino)
	if err != nil {
		return fsys.Attr{}, err
	}
	if info.IsDir() {
		return fsys.Attr{}, syscall.EACCES
	}
	rel, there, err := f.child(dir, name)
	if err == nil && there != nil {
		err = syscall.EEXIST
	}
	if err != nil {
		return fsys.Attr{}, err
	}
	up, x, y := f.both(old, rel)
	if err := up.Link(x, y); err != nil {
		return fsys.Attr{}, errno(err)
	}
	if info, err = f.lstat(rel); err != nil {
		return fsys.Attr{}, errno(err)
	}
	at := dname{dir, name}
	f.drop(at)
	delete(f.lists, dir)
	n := f.nodes[ino]
	n.more = append(n.more, at)
	f.next++
	f.dents[at] = dent{ino, f.next}
	f.byKey.add(n.key.index(n.at), ino)
	return attr(ino, info), nil
}

func (f *FS) Remove(_ context.Context, dir fsys.Ino, name string) error {
	return f.remove(dir, name, false)
}

func (f *FS) Rmdir(_ context.Context, dir fsys.Ino, name string) error {
	return f.remove(dir, name, true)
}

func (f *FS) remove(dir fsys.Ino, name string, folder bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	rel, info, err := f.child(dir, name)
	switch {
	case err != nil:
		return err
	case info == nil:
		return syscall.ENOENT
	case folder && !info.IsDir():
		return syscall.ENOTDIR
	case !folder && info.IsDir():
		return syscall.EISDIR
	}
	f.unlock()
	// On a case-blind disk name may not be the spelling that is remembered.
	at := dname{dir, name}
	at = f.spelled(f.bind(at, info, false).ino, at)
	up, last := f.in(rel)
	if err := up.Remove(last); err != nil {
		return errno(err)
	}
	f.drop(at)
	delete(f.lists, dir)
	return nil
}

func (f *FS) Rename(_ context.Context, dir fsys.Ino, name string, toDir fsys.Ino, toName string, noReplace bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	rel, info, err := f.child(dir, name)
	if err != nil {
		return err
	}
	if info == nil {
		return syscall.ENOENT
	}
	toRel, there, err := f.child(toDir, toName)
	if err != nil {
		return err
	}
	from, to := dname{dir, name}, dname{toDir, toName}
	if from == to {
		return nil
	}
	caseOnly := false
	if there != nil {
		_, links := identity(info)
		same := os.SameFile(info, there)
		caseOnly = same && dir == toDir && strings.EqualFold(name, toName) && (info.IsDir() || links == 1)
		switch {
		case caseOnly:
		case noReplace:
			return syscall.EEXIST
		case same:
			return nil
		case info.IsDir() && !there.IsDir():
			return syscall.ENOTDIR
		case !info.IsDir() && there.IsDir():
			return syscall.EISDIR
		}
	}
	d := f.bind(from, info, false)
	from = f.spelled(d.ino, from)
	var target dent
	if there != nil && !caseOnly {
		target = f.bind(to, there, false)
		to = f.spelled(target.ino, to)
	}
	f.unlock()
	// Root.Rename will not replace a folder, so an empty one is removed first.
	if there != nil && !caseOnly && there.IsDir() {
		for up := toDir; up != fsys.Root; up = f.nodes[up].at.dir {
			if up == d.ino {
				return syscall.EINVAL
			}
		}
		up, last := f.in(toRel)
		if err := up.Remove(last); err != nil {
			return errno(err)
		}
	}
	up, x, y := f.both(rel, toRel)
	if err := up.Rename(x, y); err != nil {
		return errno(err)
	}
	cookie := d.cookie
	if target.ino != 0 {
		cookie = target.cookie
		f.drop(to)
		to = dname{toDir, toName}
	} else if !caseOnly {
		f.next++
		cookie = f.next
	}
	// Resolving a case-only alias can make from and to identical.
	if from != to {
		f.drop(to)
	}
	if n := f.nodes[d.ino]; n != nil {
		delete(f.dents, from)
		if n.at == from {
			f.setName(d.ino, to)
		} else if i := slices.Index(n.more, from); i >= 0 {
			n.more[i] = to
		}
		f.dents[to] = dent{d.ino, cookie}
	}
	delete(f.lists, dir)
	delete(f.lists, toDir)
	return nil
}

// spelled is the remembered name of an inode that at led to.
func (f *FS) spelled(ino fsys.Ino, at dname) dname {
	if f.dents[at].ino == ino {
		return at
	}
	return f.nodes[ino].at
}

// unlock closes idle files where an open file would stop a rename or removal.
func (f *FS) unlock() {
	if !closeBeforeRename {
		return
	}
	for ino, h := range f.handles {
		if h.refs == 0 && h.pins == 0 {
			h.close()
			delete(f.handles, ino)
		}
	}
}

// acquire returns the open file of an inode with one more reference. The caller
// holds mu and must give the reference back.
func (f *FS) acquire(ino fsys.Ino, write bool) (*handle, error) {
	if f.closed {
		return nil, syscall.EIO
	}
	rel, info, err := f.stat(ino)
	h := f.handles[ino]
	switch {
	case err == syscall.ESTALE && h != nil && (!write || h.w != nil):
	case err != nil:
		return nil, err
	case info.IsDir():
		return nil, syscall.EISDIR
	case !info.Mode().IsRegular():
		return nil, syscall.EINVAL
	case h == nil || (write && h.w == nil):
		flag := os.O_RDONLY
		if write {
			flag = os.O_RDWR
		}
		file, err := f.openFile(rel, flag|openFlags, 0)
		if err != nil {
			return nil, errno(err)
		}
		got, err := file.Stat()
		if err != nil || !sameKey(got, info) {
			file.Close()
			return nil, syscall.ESTALE
		}
		if h == nil {
			f.evict()
			h = &handle{}
			f.handles[ino] = h
			f.startSweep()
		}
		if write {
			h.w = file
		} else {
			h.r = file
		}
	}
	h.refs++
	h.used = time.Now()
	return h, nil
}

func (f *FS) evict() {
	for len(f.handles) >= maxHandles {
		var oldest fsys.Ino
		var when time.Time
		for ino, h := range f.handles {
			if h.refs == 0 && h.pins == 0 && (oldest == 0 || h.used.Before(when)) {
				oldest, when = ino, h.used
			}
		}
		if oldest == 0 {
			return
		}
		f.handles[oldest].close()
		delete(f.handles, oldest)
	}
}

// use runs fn on the file of an inode without holding mu.
func (f *FS) use(ino fsys.Ino, write bool, fn func(*os.File) error) error {
	f.mu.Lock()
	h, err := f.acquire(ino, write)
	if err != nil {
		f.mu.Unlock()
		return err
	}
	file := h.file()
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		h.refs--
		f.mu.Unlock()
	}()
	return errno(fn(file))
}

func (f *FS) Read(_ context.Context, ino fsys.Ino, p []byte, off int64) (n int, eof bool, err error) {
	if off < 0 {
		return 0, false, syscall.EINVAL
	}
	err = f.use(ino, false, func(file *os.File) error {
		var err error
		n, err = file.ReadAt(p, off)
		if err == io.EOF {
			eof = true
			return nil
		}
		if err != nil {
			return err
		}
		info, err := file.Stat()
		if err == nil {
			eof = off+int64(n) >= info.Size()
		}
		return err
	})
	return n, eof, err
}

func (f *FS) Write(_ context.Context, ino fsys.Ino, p []byte, off int64) error {
	if off < 0 {
		return syscall.EINVAL
	}
	return f.use(ino, true, func(file *os.File) error {
		_, err := file.WriteAt(p, off)
		return err
	})
}

func (f *FS) Sync(_ context.Context, ino fsys.Ino) error {
	f.mu.Lock()
	rel, info, err := f.stat(ino)
	f.mu.Unlock()
	if err == nil && info.IsDir() {
		d, err := f.root.Open(rel)
		if err != nil {
			return errno(err)
		}
		defer d.Close()
		return errno(syncDir(d))
	}
	// macOS writes a ._ file for every file that a program makes, and a wait for
	// the disk each time would double the time that takes.
	if err == nil && (!info.Mode().IsRegular() || strings.HasPrefix(filepath.Base(rel), "._")) {
		return nil
	}
	return f.use(ino, needWriteToSync, fsync)
}

func (f *FS) Open(_ context.Context, ino fsys.Ino, write bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, info, err := f.stat(ino)
	if err == nil && !info.Mode().IsRegular() {
		return nil
	}
	h, err := f.acquire(ino, write)
	if err != nil {
		return err
	}
	h.refs--
	h.pins++
	return nil
}

func (f *FS) Release(_ context.Context, ino fsys.Ino, _ bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if h := f.handles[ino]; h != nil && h.pins > 0 {
		h.pins--
		h.used = time.Now()
	}
}

func (f *FS) Statfs(context.Context) (fsys.Stat, error) {
	s, err := statfs(f.dir)
	return s, errno(err)
}
