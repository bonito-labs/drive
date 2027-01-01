package vfs

import (
	"cmp"
	"context"
	"io"
	"maps"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/bonito-labs/drive/internal/mount/fsys"
	"github.com/bonito-labs/drive/internal/names"
)

var _ fsys.FS = (*FS)(nil)

// latest returns the number that a file has by now. A file gets a new one each time
// it moves between here and local-only.
func (f *FS) latest(ino fsys.Ino) fsys.Ino {
	for {
		to, ok := f.alias[ino]
		if !ok {
			return ino
		}
		ino = to
	}
}

// find returns a node by number, also one that is no longer shown. The caller holds f.mu.
func (f *FS) find(ino fsys.Ino) (*node, error) {
	n, ok := f.nodes[f.latest(ino)]
	if !ok || n.Gone || n.Dead != 0 || f.hidden(n) {
		return nil, syscall.ESTALE
	}
	if !n.shown() && n != f.root {
		n.last = time.Now()
	}
	return n, nil
}

func (f *FS) folder(ino fsys.Ino) (*node, error) {
	n, err := f.find(ino)
	switch {
	case err != nil:
		return nil, err
	case !n.Folder:
		return nil, syscall.ENOTDIR
	case !n.shown() && n != f.root:
		return nil, syscall.ENOENT
	}
	return n, nil
}

// isLocal says whether a number belongs to a file that lives only on this
// machine. It waits for files on their way out of a local-only name, which
// have that name until the journal is on disk.
func (f *FS) isLocal(ino fsys.Ino) (fsys.Ino, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for f.leaving > 0 {
		f.mu.Unlock()
		err := f.journal.flush(false)
		f.mu.Lock()
		if err != nil {
			break
		}
	}
	ino = f.latest(ino)
	return ino, ino&fsys.LocalBit != 0
}

// place returns the folder that holds the local-only names in n, made when wanted.
func (f *FS) place(ctx context.Context, n *node, make bool) (fsys.Ino, error) {
	if n.sub != 0 {
		return n.sub, nil
	}
	name := strconv.FormatUint(uint64(n.Ino), 10)
	a, err := f.local.Lookup(ctx, fsys.Root, name)
	if err != nil && make {
		a, err = f.local.Mkdir(ctx, fsys.Root, name, 0o700)
	}
	if err != nil {
		return 0, err
	}
	n.sub = a.Ino
	f.owner[a.Ino] = n
	return a.Ino, nil
}

// where finds a name in a folder: a node, or a local-only file. The caller holds f.mu.
func (f *FS) where(ctx context.Context, dir *node, name string) (*node, fsys.Attr, error) {
	if n := dir.children[fold(name)]; n != nil && (caseless || n.Name == norm.NFC.String(name)) {
		if f.hidden(n) {
			return nil, fsys.Attr{}, syscall.ENOENT
		}
		return n, n.give(), nil
	}
	sub, err := f.place(ctx, dir, false)
	if err != nil {
		return nil, fsys.Attr{}, syscall.ENOENT
	}
	a, err := f.local.Lookup(ctx, sub, name)
	return nil, a, err
}

func (f *FS) Getattr(ctx context.Context, ino fsys.Ino) (fsys.Attr, error) {
	if at, ok := f.isLocal(ino); ok {
		return f.local.Getattr(ctx, at)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	n, err := f.find(ino)
	if err != nil {
		return fsys.Attr{}, err
	}
	return n.give(), nil
}

func (f *FS) ReadAttr(ctx context.Context, ino fsys.Ino) (fsys.Attr, error) {
	if at, ok := f.isLocal(ino); ok {
		return f.local.Getattr(ctx, at)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	n, err := f.find(ino)
	switch {
	case err != nil:
		return fsys.Attr{}, err
	case n.old != nil:
		return fsys.Attr{}, syscall.EAGAIN
	}
	return n.give(), nil
}

func (f *FS) Lookup(ctx context.Context, dir fsys.Ino, name string) (fsys.Attr, error) {
	if at, ok := f.isLocal(dir); ok {
		return f.local.Lookup(ctx, at, name)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	d, err := f.folder(dir)
	if err != nil {
		return fsys.Attr{}, err
	}
	_, a, err := f.where(ctx, d, name)
	return a, err
}

func (f *FS) Parent(ctx context.Context, ino fsys.Ino) (fsys.Ino, error) {
	if at, ok := f.isLocal(ino); ok {
		up, err := f.local.Parent(ctx, at)
		if err != nil {
			return 0, err
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if n := f.owner[up]; n != nil {
			return n.Ino, nil
		}
		return up, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	n, err := f.find(ino)
	switch {
	case err != nil:
		return 0, err
	case n == f.root:
		return n.Ino, nil
	case !n.shown():
		return 0, syscall.ESTALE
	}
	return n.Parent, nil
}

func (f *FS) Readdir(ctx context.Context, dir fsys.Ino, after uint64, limit int) ([]fsys.DirEntry, bool, error) {
	if at, ok := f.isLocal(dir); ok {
		return f.listLocal(ctx, at, after, limit)
	}
	f.mu.Lock()
	d, err := f.folder(dir)
	if err != nil {
		f.mu.Unlock()
		return nil, false, err
	}
	var out []fsys.DirEntry
	if after < uint64(fsys.LocalBit) {
		for _, n := range d.listed()[d.position(fsys.Ino(after+1)):] {
			if len(out) == limit {
				f.mu.Unlock()
				return out, false, nil
			}
			if !f.hidden(n) {
				out = append(out, fsys.DirEntry{Name: n.Name, Cookie: uint64(n.Ino), Attr: n.give()})
			}
		}
	}
	sub, err := f.place(ctx, d, false)
	f.mu.Unlock()
	if err != nil {
		return out, true, nil
	}
	if len(out) == limit {
		return out, false, nil
	}
	if after < uint64(fsys.LocalBit) {
		after = 0
	}
	more, end, err := f.listLocal(ctx, sub, after, limit-len(out))
	if err != nil {
		return out, true, nil
	}
	return append(out, more...), end, nil
}

// sidecars says that the system keeps extended attributes in a file ._name next
// to each file. It finds those by name, and other programs trip over them.
var sidecars = runtime.GOOS == "darwin"

func sidecar(name string) bool { return sidecars && strings.HasPrefix(name, "._") }

// listLocal lists local-only names. Their cookies have LocalBit, which tells
// them from those of the drive.
func (f *FS) listLocal(ctx context.Context, sub fsys.Ino, after uint64, limit int) ([]fsys.DirEntry, bool, error) {
	after &^= uint64(fsys.LocalBit)
	for {
		out, end, err := f.local.Readdir(ctx, sub, after, limit)
		if err != nil || len(out) == 0 {
			return out, end, err
		}
		after = out[len(out)-1].Cookie
		out = slices.DeleteFunc(out, func(e fsys.DirEntry) bool { return sidecar(e.Name) })
		if len(out) > 0 || end {
			for i := range out {
				out[i].Cookie |= uint64(fsys.LocalBit)
			}
			return out, end, nil
		}
	}
}

// sprout adds a new entry that the server does not know yet.
func (f *FS) sprout(dir *node, name string, folder bool, mode uint32, now time.Time) *node {
	n := f.newNode(rec{Session: f.opt.Session, Folder: folder, Mode: mode&0o777 | 0o600, MTime: now.UnixNano(), Changed: now.UnixNano()})
	n.moved, n.wrote, n.blank = now, now, true
	if folder {
		n.Mode |= 0o700
	} else {
		n.Dirty = true
	}
	f.attach(n, dir, name, now)
	f.reuse(n, now)
	f.mark(n, now)
	f.askAgain(n, now)
	f.save(dir)
	return n
}

// checkName returns the name as the drive stores it.
func checkName(name string) (string, error) {
	if len(name) > 255 {
		return "", syscall.ENAMETOOLONG
	}
	clean, err := names.Clean(name)
	if err != nil {
		return "", syscall.EINVAL
	}
	return clean, nil
}

func (f *FS) Create(ctx context.Context, dir fsys.Ino, name string, mode uint32, exclusive bool) (fsys.Attr, error) {
	return f.make(ctx, dir, name, mode, false, exclusive)
}

func (f *FS) Mkdir(ctx context.Context, dir fsys.Ino, name string, mode uint32) (fsys.Attr, error) {
	return f.make(ctx, dir, name, mode, true, true)
}

func (f *FS) make(ctx context.Context, dir fsys.Ino, name string, mode uint32, folder, exclusive bool) (fsys.Attr, error) {
	var none fsys.Attr
	local := func(at fsys.Ino) (fsys.Attr, error) {
		if folder {
			return f.local.Mkdir(ctx, at, name, mode)
		}
		return f.local.Create(ctx, at, name, mode, exclusive)
	}
	if at, ok := f.isLocal(dir); ok {
		return local(at)
	}
	f.mu.Lock()
	d, err := f.folder(dir)
	if err != nil {
		f.mu.Unlock()
		return none, err
	}
	there, a, err := f.where(ctx, d, name)
	// Systems look for a file before they make it. One that landed is news to this
	// program, so it gets a file of its own, as if both had been made at once.
	unseen := there != nil && there.landed && there.ID != "" && !there.Folder && !exclusive && !f.readOnly()
	if err == nil && !unseen {
		f.mu.Unlock()
		if exclusive || a.Type != fsys.File {
			return none, syscall.EEXIST
		}
		return a, nil
	}
	if err := f.headless(d, name); err != nil {
		f.mu.Unlock()
		return none, err
	}
	if !unseen && d.children[fold(name)] != nil {
		f.mu.Unlock()
		return none, syscall.EEXIST
	}
	if localName(name) {
		defer f.mu.Unlock()
		sub, err := f.place(ctx, d, true)
		if err != nil {
			return none, err
		}
		a, err := local(sub)
		if err == nil {
			f.touched(d)
		}
		return a, err
	}
	if name, err = checkName(name); err == nil && f.readOnly() {
		err = syscall.EROFS
	}
	if err == nil {
		err = f.need(0)
	}
	if err != nil {
		f.mu.Unlock()
		return none, err
	}
	now := time.Now()
	if unseen {
		f.unhook(there, now)
		f.shadows[there.Ino] = there
		f.mark(there, now)
	}
	a = f.sprout(d, name, folder, mode, now).attr()
	f.mu.Unlock()
	return a, f.journal.flush(false)
}

// touched moves the times of a folder in which a local-only name came or went.
func (f *FS) touched(d *node) {
	now := time.Now()
	d.MTime = max(now.UnixNano(), d.MTime+1000)
	d.touch(now)
}

// Symlink makes a link that stays on this machine: a drive holds files and folders only.
func (f *FS) Symlink(ctx context.Context, dir fsys.Ino, name, target string) (fsys.Attr, error) {
	if at, ok := f.isLocal(dir); ok {
		return f.local.Symlink(ctx, at, name, target)
	}
	return f.beside(ctx, dir, name, func(sub fsys.Ino) (fsys.Attr, error) {
		return f.local.Symlink(ctx, sub, name, target)
	})
}

func (f *FS) Link(ctx context.Context, ino, dir fsys.Ino, name string) (fsys.Attr, error) {
	from, ok := f.isLocal(ino)
	if !ok {
		return fsys.Attr{}, syscall.ENOTSUP
	}
	if at, ok := f.isLocal(dir); ok {
		return f.local.Link(ctx, from, at, name)
	}
	if !localName(name) {
		return fsys.Attr{}, syscall.ENOTSUP
	}
	return f.beside(ctx, dir, name, func(sub fsys.Ino) (fsys.Attr, error) {
		return f.local.Link(ctx, from, sub, name)
	})
}

func (f *FS) beside(ctx context.Context, dir fsys.Ino, name string, do func(fsys.Ino) (fsys.Attr, error)) (fsys.Attr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, err := f.folder(dir)
	if err != nil {
		return fsys.Attr{}, err
	}
	if f.readOnly() && !localName(name) {
		return fsys.Attr{}, syscall.EROFS
	}
	if d.children[fold(name)] != nil {
		return fsys.Attr{}, syscall.EEXIST
	}
	sub, err := f.place(ctx, d, true)
	if err != nil {
		return fsys.Attr{}, err
	}
	a, err := do(sub)
	if err == nil {
		f.touched(d)
	}
	return a, err
}

func (f *FS) Readlink(ctx context.Context, ino fsys.Ino) (string, error) {
	if at, ok := f.isLocal(ino); ok {
		return f.local.Readlink(ctx, at)
	}
	return "", syscall.EINVAL
}

func (f *FS) Remove(ctx context.Context, dir fsys.Ino, name string) error {
	return f.unlink(ctx, dir, name, false)
}

func (f *FS) Rmdir(ctx context.Context, dir fsys.Ino, name string) error {
	return f.unlink(ctx, dir, name, true)
}

func (f *FS) unlink(ctx context.Context, dir fsys.Ino, name string, folder bool) error {
	local := f.local.Remove
	if folder {
		local = f.local.Rmdir
	}
	if at, ok := f.isLocal(dir); ok {
		return local(ctx, at, name)
	}
	f.mu.Lock()
	d, err := f.folder(dir)
	if err != nil {
		f.mu.Unlock()
		return err
	}
	n, _, err := f.where(ctx, d, name)
	if err == nil && n == nil {
		if err = local(ctx, d.sub, name); err == nil {
			f.touched(d)
		}
		f.mu.Unlock()
		return err
	}
	switch {
	case err != nil:
	case n.Folder && !folder:
		err = syscall.EISDIR
	case !n.Folder && folder:
		err = syscall.ENOTDIR
	case f.readOnly() && !n.Private:
		err = syscall.EROFS
	case folder && !f.empty(ctx, n):
		err = syscall.ENOTEMPTY
	}
	if err != nil {
		f.mu.Unlock()
		return err
	}
	f.erase(ctx, n, time.Now())
	if sub, err := f.place(ctx, d, false); sidecars && err == nil {
		f.local.Remove(ctx, sub, "._"+name)
	}
	f.save(d)
	f.mu.Unlock()
	return f.journal.flush(false)
}

// empty says whether a folder holds nothing but what the system put there.
func (f *FS) empty(ctx context.Context, n *node) bool {
	return len(n.children) == 0 && len(f.localOnly(ctx, n)) == 0
}

// localOnly lists the local-only names in a folder that someone may miss.
func (f *FS) localOnly(ctx context.Context, n *node) []string {
	sub, err := f.place(ctx, n, false)
	if err != nil {
		return nil
	}
	var out []string
	var after uint64
	for {
		list, end, err := f.local.Readdir(ctx, sub, after, 1000)
		for _, e := range list {
			if after = e.Cookie; !clutter(e.Name) {
				out = append(out, e.Name)
			}
		}
		if err != nil || end || len(list) == 0 {
			return out
		}
	}
}

// erase takes a node away as a program asked. What has it open can still use it.
func (f *FS) erase(ctx context.Context, n *node, now time.Time) {
	if n.ID != "" {
		f.bury(n, now)
		if now.Sub(f.deleted) > time.Second {
			f.deleting = now
		}
		f.deleted = now
	}
	f.rememberDelete(n)
	f.unhook(n, now)
	f.orphan(ctx, n, now)
	f.placeShadows()
}

// bury leaves a mark in the place of a node, so that its entry is deleted on the server.
func (f *FS) bury(n *node, now time.Time) {
	f.withdrawMove(n)
	f.unansweredEdit(n)
	if n.Lost {
		delete(f.byID, n.ID)
		n.ID, n.Lost = "", false
		f.withdrawEdit(n)
		return
	}
	t := f.newNode(rec{Session: f.opt.Session, Folder: n.Folder, Gone: true, Mode: n.Mode, MTime: n.MTime})
	unseen := n.Dirty && n.Base != n.RRev
	if n.shown() && !f.placed(n) {
		t.RemovedAt = f.path(n)
	}
	f.hand(n, t)
	t.moved = now
	if unseen {
		// Only the version from here was deleted. Someone else changed the file since.
		t.Gone = false
		t.show(now)
		f.shadows[t.Ino] = t
		f.mark(t, now)
		return
	}
	f.vacate(t, now, false)
	f.mark(t, now)
}

// vacate notes that the place where the server has n is free here.
func (f *FS) vacate(n *node, now time.Time, held bool) {
	if p := f.byID[n.RParent]; p != nil && n.RName != "" {
		f.vacated[place{p.Ino, fold(n.RName)}] = vacancy{n.ID, now, held}
	}
}

// hand gives the entry of one node to another.
func (f *FS) hand(from, to *node) {
	to.ID, to.RParent, to.RName, to.RCID, to.RSize = from.ID, from.RParent, from.RName, from.RCID, from.RSize
	to.RRev, to.RTime, to.RExec, to.CopyOf, to.Lost, to.Mine = from.RRev, from.RTime, from.RExec, from.CopyOf, from.Lost, from.Mine
	from.ID, from.RParent, from.RName, from.RCID, from.RRev, from.CopyOf, from.Lost, from.Mine = "", "", "", "", 0, "", false, 0
	to.Reuse, from.Reuse = from.Reuse, nil
	to.sentFile, from.sentFile = from.sentFile, sentFile{}
	if g := from.MoveFrom; g != nil {
		from.MoveFrom = nil
		if to.Gone {
			to.WithdrawPath = g.Path
		} else {
			to.MoveFrom = g
		}
	}
	to.Edit, from.Edit = from.Edit, nil
	to.pushed, to.Again, from.Again = from.pushed, cmp.Or(to.Again, from.Again), ""
	f.byID[to.ID] = to
	from.waiting = time.Time{}
	delete(f.late, from.Ino)
}

// orphan keeps a node that is not shown any more for programs that have it open.
func (f *FS) orphan(ctx context.Context, n *node, now time.Time) {
	if n.Folder {
		if sub, err := f.place(ctx, n, false); err == nil {
			delete(f.owner, sub)
			if path, err := f.local.Path(sub); err == nil {
				os.RemoveAll(path)
			}
		}
		f.forget(n)
		return
	}
	n.last, n.pulled = now, place{}
	n.Dirty = n.Dirty && n.data != nil
	delete(f.dirty, n.Ino)
	delete(f.late, n.Ino)
	f.orphans[n.Ino] = n
	f.journal.drop(uint64(n.Ino))
}

// reuse lets a new file take over the entry that was at its place a moment ago.
// Editors save by moving the old file away, or deleting it, and writing a new
// one: that is an edit, and the history of the file goes on.
func (f *FS) reuse(n *node, now time.Time) {
	key := place{n.Parent, fold(n.Name)}
	f.trackReusedName(n, key, now)
	v, ok := f.vacated[key]
	if (n.Folder || n.ID != "") && !v.held {
		return
	}
	delete(f.vacated, key)
	if !ok || now.Sub(v.at) > 5*time.Second && !v.held {
		return
	}
	old := f.byID[v.id]
	dir := f.nodes[n.Parent]
	if old == nil || old == n || old.Folder != n.Folder || old.Dead != 0 || old.RParent != dir.ID || fold(old.RName) != key.name || !old.Gone && old.Parent != dir.Ino {
		return
	}
	n.Again = f.heldBy(old)
	if n.Folder {
		f.replace(n, old, now)
		return
	}
	f.adopt(n, old, now)
}

// replace lets a folder take over the entry of one whose delete waits. What was
// in that one goes on waiting.
func (f *FS) replace(n, old *node, now time.Time) {
	if n.ID != "" {
		f.bury(n, now)
	}
	f.hand(old, n)
	f.forget(old)
	n.Quiet = false
	f.mark(n, now)
	for _, c := range f.dirty {
		if c.Gone && c.RParent == n.ID {
			c.Hold = n.Again
			f.save(c)
			f.vacate(c, now, true)
		}
	}
	for _, c := range slices.Collect(maps.Values(n.children)) {
		f.reuse(c, now)
		f.mark(c, now)
	}
}

// adopt makes the content of n an edit of the entry that old stands for.
func (f *FS) adopt(n, old *node, now time.Time) {
	if n.ID != "" {
		f.bury(n, now)
	}
	n.Base, n.fused = old.known(now), old.fused
	if old.Gone {
		n.Base = cmp.Or(old.Base, old.RRev)
	}
	// A save by replacement changes the contents, not the destination.
	// Keep the original request so one key still owns the pending move.
	if m := old.Move; m != nil {
		if m.Path == f.path(n) {
			n.Hold, n.problem, n.Move = old.Hold, old.problem, m
			old.Hold, old.problem, old.Move, old.ruled = "", "", nil, nil
		} else {
			f.withdrawMove(old)
		}
	}
	f.hand(old, n)
	n.Session = f.author(n.Session, n.Dirty)
	if !old.shown() && old.Dirty && old.Session != n.Session {
		// A save by replacement can fold two unsent edits into one.
		n.Session = ""
	}
	n.Dirty, n.Keeps = true, cmp.Or(old.Keeps, n.Keeps)
	if old.Gone {
		f.forget(old)
		return
	}
	if old.shown() {
		// The old content has a new name and becomes a file of its own.
		old.Session = f.author(old.Session, old.Dirty)
		old.Dirty, old.Base = true, 0
		f.mark(old, now)
	}
}

func (f *FS) Rename(ctx context.Context, dir fsys.Ino, name string, toDir fsys.Ino, toName string, noReplace bool) error {
	from, fromLocal := f.isLocal(dir)
	to, toLocal := f.isLocal(toDir)
	if fromLocal && toLocal {
		return f.local.Rename(ctx, from, name, to, toName, noReplace)
	}
	f.mu.Lock()
	err := f.rename(ctx, from, name, to, toName, noReplace)
	if err == nil && sidecars && !sidecar(name) {
		f.rename(ctx, from, "._"+name, to, "._"+toName, false) // macOS leaves it behind
	}
	f.mu.Unlock()
	if err != nil {
		return err
	}
	return f.journal.flush(false)
}

// spot is one end of a rename.
type spot struct {
	dir  *node    // nil inside a local-only folder
	sub  fsys.Ino // where local-only names go
	name string
	n    *node
	attr fsys.Attr
	have bool
}

func (f *FS) spot(ctx context.Context, dir fsys.Ino, name string) (s spot, err error) {
	s.name = name
	if dir&fsys.LocalBit != 0 {
		s.sub = dir
		s.attr, err = f.local.Lookup(ctx, dir, name)
		s.have = err == nil
		return s, nil
	}
	if s.dir, err = f.folder(dir); err != nil {
		return s, err
	}
	s.n, s.attr, err = f.where(ctx, s.dir, name)
	s.have = err == nil
	if s.n == nil && !s.have {
		s.n = s.dir.children[fold(name)]
		s.have = s.n != nil
	}
	s.sub = s.dir.sub
	return s, nil
}

const maxCopy = 256 << 20

func (f *FS) rename(ctx context.Context, dir fsys.Ino, name string, toDir fsys.Ino, toName string, noReplace bool) error {
	src, err := f.spot(ctx, dir, name)
	if err != nil {
		return err
	}
	dst, err := f.spot(ctx, toDir, toName)
	switch {
	case err != nil:
		return err
	case !src.have:
		return syscall.ENOENT
	case dst.have && noReplace && !(src.n != nil && src.n == dst.n):
		return syscall.EEXIST
	}
	if dst.have && !(src.n != nil && src.n == dst.n) {
		folder := dst.attr.Type == fsys.Folder
		if dst.n != nil {
			folder = dst.n.Folder
		}
		switch {
		case folder && src.attr.Type != fsys.Folder:
			return syscall.EISDIR
		case !folder && src.attr.Type == fsys.Folder:
			return syscall.ENOTDIR
		case folder && dst.n != nil && !f.empty(ctx, dst.n):
			return syscall.ENOTEMPTY
		case src.n != nil && len(src.n.Torn) > 0:
			// A write can fail even after the first part synced. Keep the original until the save is whole.
			return syscall.EIO
		}
	}
	if src.dir != dst.dir || fold(name) != fold(toName) {
		if err := f.headless(dst.dir, toName); err != nil {
			return err
		}
	}
	now := time.Now()
	stays := dst.dir == nil || localName(toName)
	if f.readOnly() && (!stays || src.n != nil && !src.n.Private) {
		return syscall.EROFS
	}
	switch {
	case src.n == nil && (stays || src.attr.Type == fsys.Symlink):
		return f.renameLocal(ctx, src, dst, noReplace, now)
	case src.n == nil:
		return f.bringIn(ctx, src, dst, now)
	case dst.dir == nil:
		return f.takeOut(ctx, src, dst, noReplace, now)
	}
	return f.renameNode(ctx, src, dst, stays, now)
}

// renameLocal moves a file that is and stays local-only.
func (f *FS) renameLocal(ctx context.Context, src, dst spot, noReplace bool, now time.Time) error {
	if dst.dir != nil {
		sub, err := f.place(ctx, dst.dir, true)
		if err != nil {
			return err
		}
		dst.sub = sub
	}
	if err := f.local.Rename(ctx, src.sub, src.name, dst.sub, dst.name, noReplace); err != nil {
		return err
	}
	if dst.n != nil {
		f.erase(ctx, dst.n, now)
	}
	for _, d := range []*node{src.dir, dst.dir} {
		if d != nil {
			f.touched(d)
		}
	}
	return nil
}

// bringIn moves a local-only file to a name that is shared.
func (f *FS) bringIn(ctx context.Context, src, dst spot, now time.Time) error {
	if src.attr.Type != fsys.File {
		return syscall.EXDEV
	}
	name, err := checkName(dst.name)
	if err != nil {
		return err
	}
	path, err := f.local.Path(src.attr.Ino)
	if err != nil {
		return err
	}
	f.next++
	file := dataName(uint64(f.next), now.UnixNano())
	if err := copyFile(path, f.files.path(file), src.attr.Nlink > 1); err != nil {
		return bare(err)
	}
	info, err := os.Stat(f.files.path(file))
	if err != nil {
		return bare(err)
	}
	// The file leaves its old name once the journal knows about the new one.
	f.leaving++
	f.journal.then(func() {
		if a, err := f.local.Lookup(f.ctx, src.sub, src.name); err == nil && a.Ino == src.attr.Ino {
			f.local.Remove(f.ctx, src.sub, src.name)
		}
		f.mu.Lock()
		f.leaving--
		f.mu.Unlock()
	})
	if src.dir != nil {
		f.touched(src.dir)
	}
	old := dst.n
	if old != nil {
		f.unhook(old, now)
	} else if dst.have {
		f.local.Remove(ctx, dst.sub, dst.name)
	}
	n := f.newNode(rec{Session: f.opt.Session, Mode: src.attr.Mode&0o777 | 0o600, MTime: src.attr.ModTime.UnixNano(), Changed: now.UnixNano(), Dirty: true})
	n.data = &data{name: file, size: info.Size(), unsynced: true, used: now}
	n.data.load(nil, nil)
	n.moved, n.wrote, n.signal = now, now, now
	if src.attr.Nlink == 1 { // otherwise it goes on under its other names
		f.alias[src.attr.Ino] = n.Ino
	}
	f.settle(ctx, n, old, dst.dir, name, now)
	return nil
}

// takeOut moves a file into a local-only folder.
func (f *FS) takeOut(ctx context.Context, src, dst spot, noReplace bool, now time.Time) error {
	n := src.n
	if n.Folder || n.size() > maxCopy {
		return syscall.EXDEV
	}
	tmp := ".bonito-" + strconv.FormatInt(now.UnixNano(), 36)
	a, err := f.local.Create(ctx, dst.sub, tmp, n.Mode, true)
	if err != nil {
		return err
	}
	// The content may have to come from the server, and nobody may wait for that.
	gen := n.gen
	f.mu.Unlock()
	err = f.copyOut(ctx, n, a.Ino)
	f.mu.Lock()
	if err == nil && (n.gen != gen || src.dir.children[fold(n.Name)] != n) {
		err = syscall.EAGAIN
	}
	if err == nil {
		mtime := stamp(n.MTime)
		f.local.Setattr(ctx, a.Ino, fsys.SetAttr{ModTime: &mtime})
		err = f.local.Rename(ctx, dst.sub, tmp, dst.sub, dst.name, noReplace)
	}
	if err != nil {
		f.local.Remove(ctx, dst.sub, tmp)
		return err
	}
	f.erase(ctx, n, now)
	f.alias[n.Ino] = a.Ino
	f.save(src.dir)
	return nil
}

func (f *FS) copyOut(ctx context.Context, n *node, to fsys.Ino) error {
	n.io.RLock()
	defer n.io.RUnlock()
	f.mu.Lock()
	v, release, err := f.hold(n)
	f.mu.Unlock()
	if err != nil {
		return err
	}
	defer release()
	buf := make([]byte, 1<<20)
	for off := int64(0); off < v.size; {
		got, err := f.readView(ctx, v, buf, off)
		if err != nil {
			return bare(err)
		}
		if err := f.local.Write(ctx, to, buf[:got], off); err != nil {
			return err
		}
		off += int64(got)
	}
	return nil
}

func (f *FS) renameNode(ctx context.Context, src, dst spot, stays bool, now time.Time) error {
	n, old := src.n, dst.n
	name := dst.name
	if !stays {
		var err error
		if name, err = checkName(name); err != nil {
			return err
		}
	} else if n.Folder {
		return syscall.EXDEV
	}
	for p := dst.dir; p != f.root && p != nil; p = f.nodes[p.Parent] {
		if p == n {
			return syscall.EINVAL
		}
	}
	if old == n {
		if n.Name == name {
			return nil
		}
		old = nil
	}
	if old == nil && dst.have && dst.n == nil {
		remove := f.local.Remove
		if dst.attr.Type == fsys.Folder {
			remove = f.local.Rmdir
		}
		if err := remove(ctx, dst.sub, dst.name); err != nil {
			return err
		}
	}
	f.withdrawMove(n)
	n.MoveSession = f.author(n.MoveSession, n.ID != "" && !f.placed(n))
	if n.ID == "" {
		// The creation and the new name will go out as one operation.
		n.Session = f.author(n.Session, n.Dirty || n.Folder)
	}
	f.unhook(n, now)
	if old != nil {
		f.unhook(old, now)
	}
	f.save(src.dir)
	n.moved, n.landed = now, false
	n.touch(now)
	if stays {
		if old != nil {
			f.dropOld(ctx, old, now)
		}
		f.rememberDelete(n)
		if id := n.ID; id != "" {
			f.bury(n, now)
			f.deleted = now
			if t := f.byID[id]; t != nil && t.Gone {
				t.Keeps = n.Ino
				f.save(t)
			}
		}
		n.Private = true
		f.attach(n, dst.dir, name, now)
		f.mark(n, now)
		f.save(dst.dir)
		return nil
	}
	n.Private = false
	if n.Dirty && n.data != nil {
		n.signal = now // renaming a new file into place ends a save
	}
	if n.ID == "" && !n.Folder {
		n.Dirty = true
	}
	if n.ID != "" && old == nil {
		f.vacate(n, now, false)
	}
	f.settle(ctx, n, old, dst.dir, name, now)
	return nil
}

// settle puts n in its new place, over the file that was there.
func (f *FS) settle(ctx context.Context, n, old, dir *node, name string, now time.Time) {
	f.attach(n, dir, name, now)
	switch {
	case old == nil:
		f.reuse(n, now)
	case old.Dirty && old.read == unread && old.ID != "" && !old.Folder && !n.Folder:
		// It came here with a save that is not sent yet, and nobody has read it here.
		f.shadows[old.Ino] = old
		f.mark(old, now)
	case !old.Folder && old.ID != "" && !n.Folder:
		// Replacing the file edits its content. A pending move belongs to
		// the entry being replaced, not to the editor's temporary file.
		n.MoveSession = old.MoveSession
		if old.Name != name {
			n.MoveSession = f.author(old.MoveSession, dir.ID != old.RParent || old.Name != old.RName)
		}
		f.adopt(n, old, now)
		f.orphan(ctx, old, now)
	default:
		if n.ID == "" && old.ID == "" {
			if n.Reuse == nil {
				n.Reuse = old.Reuse
			}
			if old.Sent != "" {
				n.sentFile = old.sentFile
			}
			if old.Dirty && old.Session != n.Session {
				n.Session = ""
			}
		}
		f.dropOld(ctx, old, now)
	}
	f.mark(n, now)
	f.askAgain(n, now)
	f.save(dir)
}

// dropOld deletes what a rename replaced.
func (f *FS) dropOld(ctx context.Context, old *node, now time.Time) {
	f.rememberDelete(old)
	if old.ID != "" {
		f.bury(old, now)
	}
	f.orphan(ctx, old, now)
}

func copyFile(from, to string, shared bool) error {
	if !shared && os.Link(from, to) == nil {
		return os.Chmod(to, 0o600)
	}
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err = io.Copy(out, in); err == nil {
		return out.Close()
	}
	out.Close()
	os.Remove(to)
	return err
}

func (f *FS) Statfs(ctx context.Context) (fsys.Stat, error) {
	st, err := f.local.Statfs(ctx)
	f.mu.Lock()
	defer f.mu.Unlock()
	st.Files = uint64(len(f.nodes))
	st.Free -= min(st.Free, uint64(spare(st.Total)))
	return st, err
}
