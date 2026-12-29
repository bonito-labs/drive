package vfs

import (
	"context"
	"math"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/mount/fsys"
	"github.com/bonito-labs/drive/internal/names"
)

// first lists a drive that this folder has never seen.
func (f *FS) first(ctx context.Context) error {
	info, err := f.drive.Info(ctx)
	if err != nil {
		return err
	}
	f.next = 1000
	f.root = &node{rec: rec{Ino: fsys.Root, Folder: true, Mode: 0o700, MTime: time.Now().UnixNano()}, children: map[string]*node{}}
	f.nodes[fsys.Root] = f.root
	f.info = info
	if err := f.listAll(ctx, info); err != nil {
		return err
	}
	return f.journal.flush(true)
}

// listAll makes the known entries match a full listing. Unsent changes stay.
func (f *FS) listAll(ctx context.Context, info api.DriveInfo) error {
	var entries []api.Entry
	// Seq 0 is an empty drive, and as_of 0 would mean now.
	for opt := (api.ListOptions{Recursive: true, AsOf: info.Seq}); info.Seq > 0; {
		page, err := f.drive.List(ctx, opt)
		if err != nil {
			return err
		}
		entries = append(entries, page.Entries...)
		if opt.Cursor = page.Cursor; opt.Cursor == "" {
			break
		}
	}
	listed := make(map[string]string, len(entries))
	for _, e := range entries {
		listed[e.ID] = e.CID
	}
	f.mu.Lock()
	restored := f.info.Epoch != info.Epoch || info.Seq < f.seq
	f.mu.Unlock()
	var lost []*node
	if restored {
		var err error
		if lost, err = f.missing(ctx, listed, info.Seq); err != nil {
			return err
		}
	}
	now := time.Now()
	f.mu.Lock()
	defer f.unlock()
	if info.Prefix != f.prefix {
		f.keepMovedChildren(f.root, now)
	}
	f.info, f.prefix = info, info.Prefix
	id := api.RootID
	if info.Prefix != "" {
		i := slices.IndexFunc(entries, func(e api.Entry) bool { return e.Path == info.Prefix })
		if i < 0 {
			return api.Errorf(api.CodeNotFound, "The folder %s this access is for is gone.", info.Prefix)
		}
		id = entries[i].ID
		entries = slices.Delete(entries, i, i+1)
	}
	initial := f.root.ID == ""
	if !initial {
		delete(f.byID, f.root.ID)
	}
	f.root.ID = id
	f.byID[id] = f.root
	f.save(f.root)

	f.resend(lost, now)
	for id, n := range f.byID {
		if _, ok := listed[id]; !ok && n != f.root && f.byID[id] == n {
			f.vanish(ctx, n, info.Seq, now)
		}
	}
	for _, e := range entries {
		n := f.byID[e.ID]
		if n != nil && n.Dead != 0 {
			f.forget(n)
			n = nil
		}
		if n == nil {
			if f.claim(e, now) {
				continue
			}
			if n = f.arrive(e, now); n != nil && initial {
				n.read = 0
			}
			continue
		}
		if restored {
			// Revisions of another history say nothing. Equal content does.
			if n.Dirty && n.Base == n.RRev && (n.RCID == e.CID || e.ModTime.UnixNano() < n.RTime) {
				n.Base = e.Rev
			} else if n.Dirty {
				n.Base = 0
			}
			n.RRev = 0
			n.read = 0
		}
		if e.Rev <= n.RRev {
			continue
		}
		f.refresh(ctx, n, e, now)
		if restored && !n.Dirty {
			n.Rev, n.Src = n.RRev, n.ID
		}
	}
	f.placeShadows()
	f.setSeq(info.Seq)
	f.relist = false
	f.acked = min(f.acked, info.Seq)
	for k, v := range map[string]string{"drive": info.ID, "name": info.Name, "epoch": info.Epoch, "prefix": info.Prefix,
		"write": strconv.FormatBool(info.Write), "max_file": strconv.FormatInt(info.Limits.MaxFileSize, 10), "relist": "false"} {
		f.journal.set(k, v)
	}
	nudge(f.wake)
	return nil
}

// missing finds what was saved here and the server does not know any more,
// because it was put back from a backup. The caller holds f.order.
func (f *FS) missing(ctx context.Context, listed map[string]string, seq int64) (lost []*node, err error) {
	var ask []rec
	f.mu.Lock()
	for id, n := range f.byID {
		switch cid, ok := listed[id]; {
		case n == f.root || n.Dirty || n.Gone || n.Dead != 0 || !n.shown():
		case n.Folder && (ok || n.Mine == 0), !n.Folder && ok && cid == n.RCID:
		case !n.Folder && n.away(), n.size() == 0 && n.data == nil && n.Mine == 0:
		default:
			ask = append(ask, n.rec)
		}
	}
	f.mu.Unlock()
	for _, r := range ask {
		if r.RRev <= seq {
			m, err := f.drive.Manifest(ctx, r.ID, r.RRev)
			code := api.CodeOf(err)
			switch {
			case err == nil && m.Entry.CID == r.RCID, err != nil && r.Folder && code == api.CodeInvalid:
				continue // it was replaced or deleted before the backup
			case err != nil && code != api.CodeNotFound && code != api.CodeInvalid:
				return nil, err
			}
		}
		f.mu.Lock()
		if n := f.byID[r.ID]; n != nil && n.RRev == r.RRev {
			lost = append(lost, n)
		}
		f.mu.Unlock()
	}
	return lost, nil
}

// resend makes the server get these again.
func (f *FS) resend(lost []*node, now time.Time) {
	for _, n := range lost {
		if n.Dirty || n.Gone || !n.shown() {
			continue
		}
		if n.Folder {
			delete(f.byID, n.ID)
			n.ID, n.RParent, n.RName, n.RRev = "", "", "", 0
		} else {
			n.Dirty, n.Base = true, n.RRev
			if n.data != nil {
				for i := range n.data.blocks {
					n.data.blocks[i].sent = false
				}
			}
		}
		f.mark(n, now)
	}
}

func (f *FS) setSeq(seq int64) {
	f.seq = seq
	for _, n := range f.dead {
		if n.Dead <= seq {
			f.forget(n)
		}
	}
	f.journal.set("seq", strconv.FormatInt(seq, 10))
}

// arrive adds an entry the mount has not seen.
func (f *FS) arrive(e api.Entry, now time.Time) *node {
	n := f.newNode(rec{Folder: e.Kind == api.Folder, Mode: 0o644, Changed: now.UnixNano()})
	if n.Folder {
		n.Mode, n.MTime = 0o755, e.ModTime.UnixNano()
	}
	n.remote(e)
	n.show(now)
	n.read = 0
	f.byID[e.ID] = n
	if !f.settleRemote(n, now) {
		f.shadows[n.Ino] = n
	}
	if f.nodes[n.Ino] == n {
		f.mark(n, now)
	}
	if n.read == 0 && !f.opt.Own(e.Actor) {
		n.unseen(now)
	}
	return f.byID[e.ID]
}

// settleRemote shows a node where the server has it. It reports false when
// something that was not sent yet is in the way.
func (f *FS) settleRemote(n *node, now time.Time) bool {
	p := f.byID[n.RParent]
	// A drive made before this was refused can hold a repository, which git here would run.
	if p == nil || !p.Folder || p == n || names.Repository(n.RName) {
		return false
	}
	if n.RName == "" || n.RName == "." || n.RName == ".." || strings.ContainsAny(n.RName, "/\x00") {
		return false // no server of ours sends that
	}
	for up := p; up != f.root; up = f.nodes[up.Parent] {
		if up == nil {
			return false
		}
		if up == n {
			return f.unmove(p, n, now) && f.settleRemote(n, now)
		}
		if up.Gone {
			// Something new is in a folder that was deleted here: the folder stays.
			up.Gone, up.Each = false, false
			if !f.settleRemote(up, now) {
				f.shadows[up.Ino] = up
				f.mark(up, now)
				return false
			}
			if f.nodes[up.Ino] != up {
				return f.settleRemote(n, now) // a folder made here took its place
			}
			f.mark(up, now)
		}
	}
	name := n.RName
	if n.Aside && strings.HasPrefix(name, swapName) {
		if name = n.Name; p.children[fold(name)] != nil && p.children[fold(name)] != n {
			name = f.freeName(p, name)
		}
	}
	key := fold(name)
	switch there := p.children[key]; {
	case there == n && n.Name == name:
		return true
	case there != nil && there != n && there.ID == "" && there.Folder && there.Quiet && !n.Folder:
		// No commit would find out that the name is taken: this folder is never sent.
		f.event(fsys.Event{Parent: p.Ino, Name: there.Name})
		f.unhook(there, now)
		f.attach(there, p, f.freeName(p, there.Name), now)
		f.mark(there, now)
		f.event(fsys.Event{Parent: p.Ino, Name: there.Name})
	case there != nil && there != n:
		if there.ID != "" || !there.Folder || !n.Folder || n.shown() {
			return false
		}
		// Both sides made the same folder. Keep the spelling already on the drive.
		f.respell(there, name)
		f.hand(n, there)
		f.absorb(there, n, now)
		return true
	}
	moved := n.shown()
	if moved {
		f.event(fsys.Event{Parent: n.Parent, Name: n.Name})
		f.unhook(n, now)
	}
	f.attach(n, p, name, now)
	n.landed = true
	if was, ok := f.left[place{p.Ino, key}]; ok && n.read != unread && was.ino != n.Ino && now.Sub(was.at) < raceWindow {
		n.read, n.swapped = unread, now
	} else if moved || n.read == unread {
		n.unseen(now)
	}
	f.event(fsys.Event{Ino: p.Ino})
	f.event(fsys.Event{Parent: p.Ino, Name: n.Name})
	return true
}

// absorb makes there the only node of a folder that had two.
func (f *FS) absorb(there, n *node, now time.Time) {
	there.Quiet = false
	for key, c := range n.children {
		if c.Private {
			continue
		}
		if there.children[fold(c.Name)] == nil {
			f.attach(c, there, c.Name, now)
		} else if c.ID == "" {
			f.attach(c, there, f.freeName(there, c.Name), now)
		} else {
			c.Parent = 0
			f.shadows[c.Ino] = c
		}
		delete(n.children, key)
		f.markNews(c, now)
	}
	if n.shown() {
		f.unhook(n, now)
	}
	if err := f.moveLocal(n, there, now); err != nil {
		// Keep the source inode for anything that could not move.
		p := f.nodes[there.Parent]
		n.Quiet, n.sorted = true, nil
		f.attach(n, p, f.freeName(p, there.Name), now)
		f.mark(n, now)
		f.event(fsys.Event{Parent: p.Ino, Name: n.Name})
		f.opt.Log("kept local files in %s: %v", f.path(n), err)
	} else {
		delete(f.owner, n.sub)
		f.forget(n)
	}
	f.mark(there, now)
}

// moveLocal moves both journaled private files and local-only directory entries.
func (f *FS) moveLocal(from, to *node, now time.Time) error {
	var list []fsys.DirEntry
	sub, err := f.place(f.ctx, from, false)
	if err == nil {
		list, _, err = f.local.Readdir(f.ctx, sub, 0, math.MaxInt)
	} else if err == syscall.ENOENT {
		err = nil
	}
	if err != nil || len(list)+len(from.children) == 0 {
		return err
	}
	dst, err := f.place(f.ctx, to, true)
	if err != nil {
		return err
	}
	defer f.event(fsys.Event{Ino: to.Ino})
	for key, c := range from.children {
		name, err := f.freeLocal(to, c.Name)
		if err != nil {
			return err
		}
		f.attach(c, to, name, now)
		delete(from.children, key)
		f.mark(c, now)
	}
	for _, e := range list {
		name, err := f.freeLocal(to, e.Name)
		if err != nil {
			return err
		}
		if err := f.local.Rename(f.ctx, sub, e.Name, dst, name, true); err != nil {
			return err
		}
		f.touched(to)
	}
	return nil
}

// freeLocal checks both kinds of names in a folder with local storage.
func (f *FS) freeLocal(dir *node, name string) (string, error) {
	free := name
	for i := 1; ; i++ {
		if dir.children[fold(free)] == nil {
			_, err := f.local.Lookup(f.ctx, dir.sub, free)
			if err == syscall.ENOENT {
				return free, nil
			}
			if err != nil {
				return "", err
			}
		}
		free = names.Conflict(name, f.host, time.Now().Format(time.DateOnly), i)
		// Keep .env copies local even when an editor replaces one by rename.
		if local := strings.Replace(free, " (", ".(", 1); !names.Local(free) && names.Local(local) {
			free = local
		}
	}
}

// unmove takes back a move made here that put p inside n, while n was moved
// inside p elsewhere.
func (f *FS) unmove(p, n *node, now time.Time) bool {
	for q := p; q != nil && q != n; q = f.nodes[q.Parent] {
		if q.ID == "" || f.placed(q) || f.byID[q.RParent] == nil {
			continue
		}
		for up := f.byID[q.RParent]; up != f.root; up = f.nodes[up.Parent] {
			if up == nil || up == q || up == n {
				return false
			}
		}
		if f.settleRemote(q, now) {
			f.mark(q, now)
			return true
		}
	}
	return false
}

func (f *FS) placeShadows() {
	now := time.Now()
	for again := true; again; {
		again = false
		for _, n := range f.shadows {
			if n.ID == "" {
				f.attach(n, f.root, f.freeName(f.root, n.Name), now)
				f.mark(n, now)
				continue
			}
			if f.settleRemote(n, now) {
				delete(f.shadows, n.Ino)
				if f.nodes[n.Ino] == n {
					f.markNews(n, now)
				}
				again = true
			}
		}
	}
}

func (f *FS) freeName(dir *node, name string) string {
	for i := 1; ; i++ {
		c := names.Conflict(name, f.host, time.Now().Format(time.DateOnly), i)
		if dir.children[fold(c)] == nil {
			return c
		}
	}
}

// keepMovedChildren cancels unlinks under a folder moved elsewhere.
// A child's revision alone cannot tell us its path changed. With a
// folder grant the moved folder can be the root of the mount itself.
func (f *FS) keepMovedChildren(dir *node, now time.Time) {
	for _, child := range f.dirty {
		if child.Gone && (dir == f.root || f.within(child, dir)) {
			f.unbury(child, now)
		}
	}
}

// refresh takes over what the server says about a known entry.
func (f *FS) refresh(ctx context.Context, n *node, e api.Entry, now time.Time) {
	if n.Dead != 0 {
		return
	}
	if n == f.root {
		if e.Path != f.prefix {
			f.keepMovedChildren(n, now)
		}
		n.RRev, f.prefix = e.Rev, e.Path
		f.info.Prefix = e.Path
		f.journal.set("prefix", e.Path)
		return
	}
	there, was, had, from := f.placed(n), n.Rev, n.RCID, n.RRev
	ours := n.Sent != "" && n.Sent == e.CID
	moved := n.movedElsewhere(e)
	n.remote(e)
	n.Lost = false
	if had != e.CID && !ours {
		n.Mine = 0
	}
	// If the folder arrived where we already show it, an unlink
	// here could have been made under that new name.
	if moved && n.Folder && !n.Gone && !f.placed(n) {
		f.keepMovedChildren(n, now)
	}
	switch {
	case n.Gone && (moved || n.WithdrawPath != "" && e.Rev > from):
		// Don't follow a move with a delete. A withdrawn create also
		// needs the original revision, even at the same location.
		f.unbury(n, now)
		return
	case n.Gone:
		if had != e.CID && !ours && !n.Folder {
			// The file was edited elsewhere after it was deleted here. The edit wins.
			n.Gone, n.Each, n.Base = false, false, 0
			n.show(now)
			if !f.settleRemote(n, now) {
				f.shadows[n.Ino] = n
			}
		}
	case n.Dirty:
		if ours {
			// An answer that got lost: the content here was made from this revision.
			n.Base = e.Rev
		} else if had == e.CID && n.Base == from {
			n.Base = e.Rev // only its place changed
		}
	case n.CID != e.CID || n.exec() != e.Exec:
		f.renew(n, now)
	default:
		n.Rev, n.Src = e.Rev, e.ID
		if n.read == was {
			n.read = n.Rev
		}
	}
	if !n.Gone && (there || !n.shown()) {
		var old place
		if moved && there && !n.Folder && !n.Dirty && !ours {
			old = place{n.Parent, fold(n.Name)}
		}
		f.followPlace(n, now)
		// A move and edit can arrive in one commit. The content
		// shown by unhook may already be the edited version.
		if old.dir != 0 {
			if left := f.left[old]; left.ino == n.Ino && left.at.Equal(now) {
				left.cid = had
				f.left[old] = left
			}
		}
	}
	if ours {
		f.mark(n, now)
	} else {
		f.markNews(n, now)
	}
}

// followPlace follows a remote move unless another file is in the way.
func (f *FS) followPlace(n *node, now time.Time) {
	if f.settleRemote(n, now) {
		return
	}
	if n.shown() {
		f.event(fsys.Event{Parent: n.Parent, Name: n.Name})
		f.unhook(n, now)
	}
	f.shadows[n.Ino] = n
}

const (
	readPause  = 500 * time.Millisecond
	maxWaiting = 30 * time.Second
	// A program looks at a file and then reads it with a few calls.
	readTime    = 5 * time.Millisecond
	maxReadTime = 30 * time.Millisecond
	// oldTime is how long kernels go by what they know of a file, and some.
	oldTime = 3 * time.Second
)

// reading says whether a program is in the middle of the file.
func (n *node) reading(now time.Time) bool {
	return !n.atEnd && n.size() > n.readEnd && now.Sub(n.readAt) < readPause
}

func (f *FS) tryLate(n *node) {
	f.mu.Lock()
	defer f.unlock()
	switch {
	case f.ctx.Err() != nil:
	case f.late[n.Ino] == n:
		f.showLate(n, time.Now())
	case f.nodes[n.Ino] == n && n.old != nil && n.readers == 0:
		f.event(fsys.Event{Ino: n.Ino}) // who looked during the read was told of the old content
	}
}

func (f *FS) showLate(n *node, now time.Time) {
	if n.Dirty || n.Gone || !n.shown() || n.CID == n.RCID && n.Rev == n.RRev {
		delete(f.late, n.Ino)
		return
	}
	f.renew(n, now)
	if n.waiting.IsZero() {
		f.save(n)
	}
}

// renew shows the server's content, after a reader in the middle of the old
// content is done with it.
func (f *FS) renew(n *node, now time.Time) {
	if n.waiting.IsZero() {
		n.waiting = now
	}
	waited := now.Sub(n.waiting)
	just := now.Sub(n.asked) < readTime && waited < maxReadTime
	if just || (n.answering(now) || n.reading(now)) && waited < maxWaiting {
		f.late[n.Ino] = n
		if just || n.readers == 0 && n.answering(now) {
			time.AfterFunc(readTime, func() { f.tryLate(n) })
		}
		return
	}
	delete(f.late, n.Ino)
	n.outdate()
	f.dropData(n)
	n.show(now)
	f.event(fsys.Event{Ino: n.Ino})
}

// discard deletes local bytes once the journal does not refer to them any more.
func (f *FS) discard(d *data) {
	f.journal.then(func() { f.files.remove(d.name) })
}

func (f *FS) dropData(n *node) {
	if n.data != nil {
		f.discard(n.data)
		n.data = nil
	}
}

// vanish handles an entry that is gone from the server as of seq.
func (f *FS) vanish(ctx context.Context, n *node, seq int64, now time.Time) {
	if n == f.root {
		for _, c := range f.children(n) {
			f.vanish(ctx, c, seq, now)
		}
		return
	}
	if n.Folder {
		for _, c := range f.children(n) {
			if c.ID != "" {
				f.vanish(ctx, c, seq, now)
			}
		}
	}
	switch {
	case n.Dead != 0:
		return
	case n.Gone:
		f.withdrawEdit(n)
		f.forget(n)
		return
	case n.Folder:
		f.vanishFolder(ctx, n, now)
		return
	case n.Dirty || n.shown() && (!f.placed(n) || n.Again != ""):
		// Changed, moved or made again here: that survives the delete.
		if !n.shown() {
			p := f.byID[n.RParent]
			if p == nil || p.Gone || !f.reachable(p) {
				p = f.root
			}
			f.attach(n, p, f.freeName(p, n.RName), now)
			f.event(fsys.Event{Parent: p.Ino, Name: n.Name})
		}
		if !n.Dirty {
			n.Session = n.MoveSession
		}
		// A delete does not ask to put back what still waits for a person,
		// also if it was saved over since.
		if h := n.Edit; n.Dirty && n.Hold == "" && h != nil && h.Hold != "" {
			n.Hold, n.problem = h.Hold, "A person has to approve this change: bonito approve "+h.Hold
		}
		n.Lost, n.Dirty, n.RRev = true, true, max(n.RRev, seq)
		f.markNews(n, now)
		return
	}
	f.gone(ctx, n, now)
}

func (f *FS) gone(ctx context.Context, n *node, now time.Time) {
	if n.shown() {
		f.event(fsys.Event{Ino: n.Parent})
		f.event(fsys.Event{Parent: n.Parent, Name: n.Name})
	}
	f.event(fsys.Event{Ino: n.Ino})
	at := place{n.Parent, n.Name}
	f.unhook(n, now)
	delete(f.byID, n.ID)
	n.ID = ""
	delete(f.shadows, n.Ino)
	f.orphan(ctx, n, now)
	n.pulled = at
}

// revive shows a file again that was deleted elsewhere while a program here had
// it open, because the program wrote to it.
func (f *FS) revive(n *node, now time.Time) {
	dir, name := f.nodes[n.pulled.dir], n.pulled.name
	n.pulled = place{}
	if dir == nil || dir != f.root && !f.reachable(dir) {
		dir = f.root
	}
	if there := dir.children[fold(name)]; there != nil {
		name = f.freeName(dir, name)
	}
	f.attach(n, dir, name, now)
	n.Dirty, n.Base, n.moved = true, 0, now
	f.event(fsys.Event{Ino: dir.Ino})
	f.event(fsys.Event{Parent: dir.Ino, Name: name})
	f.save(dir)
}

// children lists what is in a folder here or was in it on the server.
func (f *FS) children(n *node) []*node {
	var out []*node
	for _, c := range n.children {
		if c.ID == "" || c.RParent == n.ID {
			out = append(out, c)
		}
	}
	for _, set := range []map[fsys.Ino]*node{f.dirty, f.shadows} {
		for _, c := range set {
			if c.ID != "" && c.RParent == n.ID && !slices.Contains(out, c) {
				out = append(out, c)
			}
		}
	}
	return out
}

func (f *FS) reachable(n *node) bool {
	for ; n != f.root; n = f.nodes[n.Parent] {
		if n == nil {
			return false
		}
	}
	return true
}

func (f *FS) vanishFolder(ctx context.Context, n *node, now time.Time) {
	kept := len(n.children) > 0 || len(f.localOnly(ctx, n)) > 0 || n.shown() && (!f.placed(n) || n.Again != "")
	if !kept {
		f.gone(ctx, n, now)
		return
	}
	wanted := n.shown() && (!f.placed(n) || n.Again != "") // someone here gave it this place
	if !n.shown() {
		// Something not sent yet is in a folder that had no place of its own.
		p := f.byID[n.RParent]
		if p == nil || p.Gone || !f.reachable(p) {
			p = f.root
		}
		f.attach(n, p, f.freeName(p, n.RName), now)
	}
	delete(f.byID, n.ID)
	delete(f.shadows, n.Ino)
	n.ID, n.RParent, n.RName, n.RRev = "", "", "", 0
	n.Session = n.MoveSession
	n.Quiet = !wanted
	f.markNews(n, now)
}

// withContent gives an entry the content it had at the end of a commit. A commit
// can change an entry more than once, and only the last content can be read.
func withContent(e, end api.Entry) api.Entry {
	if !end.Deleted {
		e.CID, e.Size, e.Exec, e.ModTime = end.CID, end.Size, end.Exec, end.ModTime
	}
	return e
}

// apply takes one page of changes. The caller holds f.order.
func (f *FS) apply(ctx context.Context, page api.ChangePage) error {
	now := time.Now()
	f.mu.Lock()
	defer f.unlock()
	type step struct {
		seq int64
		id  string
	}
	last, news := map[step]api.Entry{}, map[step]bool{}
	for _, c := range page.Changes {
		last[step{c.Seq, c.Entry.ID}] = c.Entry
	}
	for _, c := range page.Changes {
		if c.Seq <= f.seq {
			continue
		}
		e, at := c.Entry, step{c.Seq, c.Entry.ID}
		n := f.byID[e.ID]
		if n != nil && n.Dead >= c.Seq {
			continue
		}
		if n != nil && n.Dead != 0 { // someone brought it back
			f.forget(n)
			n = nil
		}
		if !news[at] {
			if n != nil && n.RRev >= c.Seq && n != f.root {
				continue
			}
			news[at] = true
		}
		e = withContent(e, last[at])
		switch {
		case e.Deleted:
			if n != nil {
				f.vanish(ctx, n, c.Seq, now)
			}
		case n == nil:
			if f.claim(e, now) {
				continue
			}
			if f.byID[e.Parent] == nil && e.Path != f.prefix {
				// Its folder came back or into view: only a listing tells what else is in it.
				f.relist = true
			}
			f.arrive(e, now)
		default:
			f.refresh(ctx, n, e, now)
		}
		if c.Kind == api.OpRestore && e.Kind == api.Folder {
			f.relist = true
		}
	}
	f.placeShadows()
	f.setSeq(max(f.seq, page.Next))
	if f.relist {
		f.journal.set("relist", "true")
	}
	f.stir()
	nudge(f.wake)
	return nil
}

// claim recognizes a new entry as one that was sent from here in a commit whose
// answer got lost.
func (f *FS) claim(e api.Entry, now time.Time) bool {
	p := f.byID[e.Parent]
	if p == nil || e.Kind != api.File {
		return false
	}
	n := p.children[fold(e.Name)]
	if n == nil || n.ID != "" || n.Folder || n.Sent == "" || n.Sent != e.CID {
		return false
	}
	// Someone else can make the same file in the same place.
	if !f.sentAs(e, n.SentTime, n.SentBy) {
		return false
	}
	n.remote(e)
	n.Base, n.Mine = e.Rev, now.UnixNano()
	f.byID[e.ID] = n
	f.mark(n, now)
	return true
}

func (f *FS) sentAs(e api.Entry, modified time.Time, session string) bool {
	return !modified.IsZero() && modified.Equal(e.ModTime) && names.Line(session) == e.Actor.Session && f.opt.Own(e.Actor)
}

// respell keeps the same folded key in the parent.
func (f *FS) respell(n *node, name string) {
	if n.Name != name {
		f.event(fsys.Event{Parent: n.Parent, Name: n.Name})
		n.Name = name
		f.event(fsys.Event{Parent: n.Parent, Name: name})
	}
}

// follow keeps the files current until the FS closes.
func (f *FS) follow() {
	defer f.wg.Done()
	pause := time.Duration(0)
	for f.ctx.Err() == nil {
		began := time.Now()
		err := f.session()
		if f.ctx.Err() != nil {
			return
		}
		if err != nil {
			f.disconnected(err)
		}
		if time.Since(began) > 10*time.Second {
			pause = 0
		}
		pause = min(max(2*pause, 100*time.Millisecond), 5*time.Second)
		if err == nil {
			pause = 100 * time.Millisecond
		}
		select {
		case <-f.ctx.Done():
		case <-f.prod:
		case <-time.After(pause):
		}
	}
}

// session follows the feed over one connection.
func (f *FS) session() error {
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	info, err := f.drive.Info(ctx)
	if err != nil {
		return err
	}
	if err := f.recoverDeletes(ctx, info); err != nil {
		return err
	}
	f.mu.Lock()
	again := f.relist || info.Epoch != f.info.Epoch || info.Seq < f.seq || info.Prefix != f.prefix
	f.info.Name, f.info.Write, f.info.Limits = info.Name, info.Write, info.Limits
	if !again {
		f.journal.set("write", strconv.FormatBool(info.Write))
	}
	f.mu.Unlock()
	if again {
		if err := f.list(ctx); err != nil {
			return err
		}
	}
	if err := f.catchUp(ctx); err != nil {
		return err
	}
	f.fine()
	f.checkHeld(ctx)
	f.mu.Lock()
	seq := f.seq
	f.mu.Unlock()
	news, err := f.drive.Watch(ctx, seq)
	if err != nil {
		return err
	}
	// A connection can die without a sign.
	check := time.NewTicker(30 * time.Second)
	defer check.Stop()
	held := time.NewTicker(5 * time.Second)
	defer held.Stop()
	for {
		select {
		case <-held.C:
			f.checkHeld(ctx)
			continue
		case _, ok := <-news:
			if !ok {
				return nil
			}
		case <-f.prod:
		case <-check.C:
		}
		if err := f.catchUp(ctx); err != nil {
			return err
		}
		f.fine()
		f.checkHeld(ctx)
	}
}

func (f *FS) list(ctx context.Context) error {
	f.order.Lock()
	defer f.order.Unlock()
	if err := f.ctx.Err(); err != nil {
		return err
	}
	info, err := f.drive.Info(ctx)
	if err != nil {
		return err
	}
	return f.listAll(ctx, info)
}

// catchUp applies every change there is.
func (f *FS) catchUp(ctx context.Context) error {
	for {
		f.order.Lock()
		// A sender can release order on Close before cancellation reaches
		// this session. Leave its news for the next mount to see after
		// looking up the answer.
		if err := f.ctx.Err(); err != nil {
			f.order.Unlock()
			return err
		}
		f.mu.Lock()
		seq := f.seq
		f.mu.Unlock()
		page, err := f.drive.Changes(ctx, seq, 0)
		if err == nil {
			err = f.apply(ctx, page)
		}
		f.order.Unlock()
		if err != nil {
			return err
		}
		f.mu.Lock()
		relist := f.relist
		f.mu.Unlock()
		if relist {
			if err := f.list(ctx); err != nil {
				return err
			}
			continue
		}
		if !page.More {
			if !f.current.Swap(true) {
				nudge(f.wake)
			}
			return nil
		}
	}
}
