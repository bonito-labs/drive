package vfs

import (
	"context"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/mount/fsys"
)

func (f *FS) Open(ctx context.Context, ino fsys.Ino, write bool) error {
	if at, ok := f.isLocal(ino); ok {
		return f.local.Open(ctx, at, write)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	n, err := f.find(ino)
	if err != nil {
		return err
	}
	if write && f.readOnly() && !n.Private {
		return syscall.EROFS
	}
	n.tracked = true
	n.opens++
	if write {
		n.writers++
	}
	return nil
}

func (f *FS) Release(ctx context.Context, ino fsys.Ino, write bool) {
	if at, ok := f.isLocal(ino); ok {
		f.local.Release(ctx, at, write)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	n, err := f.find(ino)
	if err != nil {
		return
	}
	n.opens = max(0, n.opens-1)
	if write {
		n.writers = max(0, n.writers-1)
		n.signal = time.Now()
		f.changedHere(n)
	}
	if n.opens == 0 && !n.shown() && n != f.root {
		f.forget(n)
	}
}

const readAhead = 4 // blocks

func (f *FS) Read(ctx context.Context, ino fsys.Ino, p []byte, off int64) (int, bool, error) {
	if at, ok := f.isLocal(ino); ok {
		return f.local.Read(ctx, at, p, off)
	}
	f.mu.Lock()
	n, err := f.find(ino)
	if err == nil && n.Folder {
		err = syscall.EISDIR
	}
	if err != nil {
		f.mu.Unlock()
		return 0, false, err
	}
	now := time.Now()
	f.mu.Unlock()

	n.io.RLock()
	defer n.io.RUnlock()
	f.mu.Lock()
	v, release, err := f.hold(n)
	if err != nil {
		f.mu.Unlock()
		return 0, false, err
	}
	defer release()
	if n.old != nil {
		if now.Sub(n.came) < oldTime {
			v = *n.old
		} else {
			n.old = nil
		}
	}
	whole, err := n.whole(off, int64(len(p)))
	if err != nil {
		f.mu.Unlock()
		return 0, false, err
	}
	p = p[:whole]
	n.readers++
	defer f.answer(n)
	n.readAt, n.asked = now, now
	// Kernels read ahead with several calls at once, which come in any order.
	if off > n.readEnd+api.BlockSize || off < n.readEnd-api.BlockSize {
		n.run = 0
	}
	n.run += int64(len(p))
	n.readEnd = min(off+int64(len(p)), v.size)
	n.atEnd = n.readEnd >= v.size
	// To change part of a page, kernels read the rest of it. That is no look at the file.
	look := off == 0 || n.read != unread
	remember := look && n.read != v.rev && (n.UnreadAt != 0 || n.Merged != nil && !n.Dirty)
	gen, swapped := n.gen, n.swapped
	if look && !remember {
		n.read = v.rev
	}
	if n.old == nil {
		n.ends = nil
	}
	if now.Sub(n.slip.at) > slipTime {
		n.slip = slip{}
	}
	run := n.run
	if n.data != nil {
		n.data.used = now
	}
	f.mu.Unlock()

	if v.data == nil && v.inline == nil && off == 0 && v.size > 0 && v.size <= api.MaxInline {
		f.pass(n, v.cid, now)
	}
	// Two blocks read in a row are a sign of more to come.
	if v.data == nil && v.inline == nil && run >= 2*api.BlockSize {
		f.ahead(ctx, v, off+int64(len(p)), min(readAhead, int(run/api.BlockSize)))
	}
	got, err := f.readView(ctx, v, p, off)
	if err != nil {
		if !transient(err) {
			f.opt.Log("cannot read %s: %v", v.src, err)
		}
		return got, false, bare(err)
	}
	// Only a successful read can retire the journal's protection for an
	// unseen move or merge. The name may have changed during the read.
	if remember && (got > 0 || v.size == 0 && off == 0) {
		f.mu.Lock()
		if n.gen == gen && n.swapped == swapped && n.shown() && n.read != v.rev {
			n.read = v.rev
			if !n.Dirty {
				n.fused = nil
			}
			f.save(n)
		}
		f.mu.Unlock()
	}
	return got, off+int64(got) >= v.size, nil
}

func (f *FS) answer(n *node) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n.readers--
	n.answered = time.Now()
	if n.readers == 0 && (f.late[n.Ino] == n || n.old != nil) {
		time.AfterFunc(readTime, func() { f.tryLate(n) })
	}
}

func (f *FS) ahead(ctx context.Context, v view, from int64, count int) {
	blocks, err := f.manifest(ctx, v.cid, v.src, v.rev, v.size)
	if err != nil {
		return
	}
	first := int(from / api.BlockSize)
	for i := first; i < min(len(blocks), first+count); i++ {
		f.cache.Prefetch(blocks[i], api.BlockLen(v.size, int64(i)), f.fetch)
	}
}

// edit makes a node ready for a change of its bytes. fresh means that nothing
// of the old content is kept, and at is where a write goes, or -1. The caller
// holds n.io for writing.
func (f *FS) edit(ctx context.Context, ino fsys.Ino, fresh bool, at int64) (n *node, d *data, err error) {
	for d == nil && err == nil {
		n, d, err = f.tryEdit(ctx, ino, fresh, at)
	}
	return n, d, err
}

// tryEdit returns no data if the file changed under its hands.
func (f *FS) tryEdit(ctx context.Context, ino fsys.Ino, fresh bool, at int64) (*node, *data, error) {
	f.mu.Lock()
	n, err := f.find(ino)
	switch {
	case err != nil:
	case n.Folder:
		err = syscall.EISDIR
	case f.readOnly() && !n.Private:
		err = syscall.EROFS
	}
	if err != nil {
		f.mu.Unlock()
		return nil, nil, err
	}
	v := f.viewOf(n)
	f.mu.Unlock()

	var under []string
	if v.data == nil && !fresh {
		short, cancel := f.patience(ctx)
		under, err = f.manifest(short, v.cid, v.src, v.rev, v.size)
		cancel()
		if ctx.Err() != nil {
			return nil, nil, bare(ctx.Err())
		} else if err != nil {
			under = make([]string, api.BlockCount(v.size)) // asked for again later
		} else {
			f.journal.keepManifest(v.cid, under)
		}
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if fresh && n.Dirty && n.read == unread && n.ID != "" && n.shown() && !n.Private {
		if err := f.leave(n); err != nil {
			return nil, nil, err
		}
		return n, n.data, nil
	}
	if n.data == nil {
		if !fresh && (n.CID != v.cid || v.data != nil) { // it changed, or was dropped to free space
			return nil, nil, nil
		}
		now := time.Now()
		file, release, err := f.files.create(strconv.FormatUint(uint64(n.Ino), 10))
		if err != nil {
			return nil, nil, err
		}
		d := &data{name: filepath.Base(file.Name()), used: now}
		if !fresh {
			d.size, d.underSize, d.under, d.underCID, d.underSrc, d.underRev = v.size, v.size, under, v.cid, v.src, v.rev
			err = file.Truncate(v.size)
		}
		release()
		if err != nil {
			f.files.remove(d.name)
			return nil, nil, bare(err)
		}
		d.load(nil, nil)
		n.data, n.news = d, true
	}
	if session := f.author(n.Session, n.Dirty); session != n.Session {
		n.Session, n.news = session, true
	}
	if !n.Dirty {
		// A range restored from the journal has no time. Keep it until repaired.
		if len(n.Torn) > 0 && !n.tornAt.IsZero() && time.Since(n.tornAt) > tornTime {
			n.Torn, n.problem = nil, ""
			f.brand(n, 0o600)
		}
		if fresh || n.read == unread && at >= 0 && at != n.size() {
			n.Base = n.known(time.Now())
		} else {
			n.Base = n.Rev
		}
		n.Dirty, n.news = true, true
	} else if time.Since(n.wrote) > quietOpen && (fresh || !n.uploads && !n.queued || !f.onlineSince(n.wrote)) {
		// A draft can sit offline longer than maxOpen. Give the next
		// save its own time to finish when the drive reconnects.
		n.since = time.Now()
	}
	n.gen++
	n.old = nil
	if n.Hold != "" && !n.Gone && n.Move == nil {
		// The wait for a decision is not part of the new save.
		n.since = time.Now()
		n.Hold, n.problem = "", "" // the new content is another question
	}
	if !n.Private {
		f.askAgain(n, time.Now())
	}
	return n, n.data, nil
}

// A slow upload can still be working on the previous write. Restarting
// maxOpen on every such write can keep a growing file off the drive
// forever. An upload that only started on reconnect gets no exception.
func (f *FS) onlineSince(at time.Time) bool {
	f.line.mu.Lock()
	defer f.line.mu.Unlock()
	return f.current.Load() && f.line.state == Connected && !f.line.since.After(at)
}

// leave makes n a new and empty file. What it was came here with a save that is
// not sent yet, and nobody has read it here. It goes on as a node of its own,
// and the server puts the new file beside it.
func (f *FS) leave(n *node) error {
	now := time.Now()
	file, release, err := f.files.create(strconv.FormatUint(uint64(n.Ino), 10))
	if err != nil {
		return err
	}
	d := &data{name: filepath.Base(file.Name()), used: now}
	release()
	d.load(nil, nil)
	was := f.newNode(n.rec)
	was.Parent, was.data, was.gen = 0, n.data, n.gen
	was.since, was.moved, was.wrote, was.signal, was.tornAt = n.since, n.moved, n.wrote, n.signal, n.tornAt
	was.read, was.swapped, was.fused, was.prep, was.pushed = n.read, n.swapped, n.fused, n.prep, n.pushed
	f.hand(n, was)
	n.rec = rec{Session: f.opt.Session, Ino: n.Ino, Parent: n.Parent, Name: n.Name, Mode: n.Mode, MTime: n.MTime, Changed: n.Changed, Dirty: true}
	n.data, n.read, n.fused, n.prep, n.old, n.landed = d, 0, nil, nil, nil, false
	n.problem, n.failures, n.retry, n.since = "", 0, time.Time{}, now
	n.gen++
	f.shadows[was.Ino] = was
	f.mark(was, now)
	f.mark(n, now)
	return nil
}

// edited notes a finished change of bytes. The caller holds n.io, so that the
// record on disk is never behind what a later change does to the file.
func (f *FS) edited(n *node, d *data, record bool) error {
	now := time.Now()
	f.mu.Lock()
	if _, known := f.dirty[n.Ino]; !known && (n.shown() || n == f.root) {
		record = true
	}
	record = record || n.news
	// How long a program pauses between writes tells how long to wait for more.
	switch gap := now.Sub(n.wrote); {
	case gap > time.Minute:
		n.gap = 0
	case n.signal.Before(n.wrote) && !n.blank:
		n.gap = max(n.gap, gap)
	}
	// A sync or close can share a clock tick with the next write.
	// Its signal belongs to the previous edit.
	n.signal = time.Time{}
	n.wrote, n.blank = now, d.size == 0
	n.MTime = max(now.UnixNano(), n.MTime+1000)
	n.touch(now)
	n.read = n.Rev
	if n.prep != nil && !n.usable(n.prep, now) {
		n.prep = nil
	}
	d.used = now
	if n.pulled.dir != 0 && !n.shown() {
		f.revive(n, now)
		n.detached = false
		record = true
	}
	if record && n.shown() {
		f.mark(n, now)
	} else {
		f.changedHere(n)
	}
	f.unlock()
	if record {
		return f.journal.flush(false)
	}
	return nil
}

func (f *FS) ioOf(ino fsys.Ino) (*node, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.find(ino)
}

func (f *FS) Write(ctx context.Context, ino fsys.Ino, p []byte, off int64) error {
	if at, ok := f.isLocal(ino); ok {
		return f.local.Write(ctx, at, p, off)
	}
	if off < 0 {
		return syscall.EINVAL
	}
	n, err := f.ioOf(ino)
	if err != nil {
		return err
	}
	if limit := f.maxFile(); limit > 0 && off+int64(len(p)) > limit {
		f.tear(n, off, int64(len(p)), syscall.EFBIG)
		return syscall.EFBIG
	}
	if len(p) == 0 {
		return nil
	}
	n.io.Lock()
	defer n.io.Unlock()
	err = f.need(int64(len(p)))
	var d *data
	if err == nil {
		var now *node // a file on its way out of a local-only name can have got another
		if now, d, err = f.edit(ctx, ino, false, off); err == nil {
			n = now
		}
	}
	at := off
	if err == nil {
		f.mu.Lock()
		at = n.slide(off, int64(len(p)), time.Now())
		f.mu.Unlock()
		var changed bool
		changed, err = f.writeData(ctx, n, d, p, at)
		err = either(err, f.edited(n, d, changed))
	}
	if err != nil {
		f.tear(n, at, int64(len(p)), err)
	} else {
		f.kept(n, at, int64(len(p)))
	}
	return err
}

func either(a, b error) error {
	if a != nil {
		return bare(a)
	}
	return b
}

func (f *FS) maxFile() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.info.Limits.MaxFileSize
}

func (f *FS) Setattr(ctx context.Context, ino fsys.Ino, set fsys.SetAttr) (fsys.Attr, error) {
	var none fsys.Attr
	if at, ok := f.isLocal(ino); ok {
		return f.local.Setattr(ctx, at, set)
	}
	n, err := f.ioOf(ino)
	if err != nil {
		return none, err
	}
	if set.Size != nil {
		if err := f.cut(ctx, n, *set.Size); err != nil {
			return none, err
		}
	}
	f.mu.Lock()
	if set.ModTime != nil && set.Mode == nil && set.Size == nil && set.ModTime.UnixNano() == n.oldTime && time.Since(n.came) < oldTime {
		set.ModTime = nil // macOS puts back the time when it is done with extended attributes
	}
	if set.Mode == nil && set.ModTime == nil {
		defer f.mu.Unlock()
		return n.give(), nil
	}
	if f.readOnly() && !n.Private {
		f.mu.Unlock()
		return none, syscall.EROFS
	}
	now := time.Now()
	if set.Mode != nil {
		was := n.exec()
		n.Mode = *set.Mode & 0o777
		if !n.Folder && was != n.exec() {
			n.Session = f.author(n.Session, n.Dirty)
			if !n.Dirty {
				n.Dirty, n.Base = true, n.Rev
			}
			n.gen++
			n.moved = now
			if n.detached {
				// Changing the executable bit alone is also an edit.
				f.revive(n, now)
				n.detached = false
			}
		}
	}
	if set.ModTime != nil {
		n.MTime = set.ModTime.UnixNano()
	}
	n.touch(now)
	if n.Hold != "" && (n.Folder || n.shown() && !n.Dirty) {
		f.save(n) // the drive gets none of this, so it is no new question
	} else if n.shown() || n == f.root {
		f.mark(n, now)
	}
	a := n.give()
	f.unlock()
	return a, f.journal.flush(false)
}

func (f *FS) cut(ctx context.Context, n *node, size int64) error {
	n.io.Lock()
	defer n.io.Unlock()
	f.mu.Lock()
	same := n.size() == size
	if same && len(n.Torn) > 0 {
		f.torn(n, clip(n.Torn, size))
	}
	f.mu.Unlock()
	if same || n.Folder {
		return nil
	}
	if limit := f.maxFile(); size < 0 || limit > 0 && size > limit {
		return syscall.EFBIG
	}
	n, d, err := f.edit(ctx, n.Ino, size == 0, -1)
	if err != nil {
		return err
	}
	f.mu.Lock()
	n.ends, n.slip = nil, slip{}
	f.mu.Unlock()
	file, release, err := f.files.open(d.name)
	if err != nil {
		return err
	}
	defer release()
	changed, err := f.resizeData(ctx, n, d, file, size)
	if err = either(err, f.edited(n, d, changed)); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(n.Torn) > 0 {
		f.torn(n, clip(n.Torn, size))
	}
	return nil
}

func (f *FS) Sync(ctx context.Context, ino fsys.Ino) error {
	if at, ok := f.isLocal(ino); ok {
		return f.local.Sync(ctx, at)
	}
	n, err := f.ioOf(ino)
	if err != nil {
		return err
	}
	n.io.RLock()
	f.mu.Lock()
	d, gen := n.data, n.gen
	sync := d != nil && d.unsynced && n.Dirty
	if sync && n.shown() {
		f.save(n)
	}
	f.mu.Unlock()
	if sync {
		file, release, ferr := f.files.open(d.name)
		if err = ferr; err == nil {
			err = bare(syncFile(file))
			release()
		}
	}
	n.io.RUnlock()
	if sync && err == nil {
		err = f.journal.flush(true)
	}
	if err == nil {
		f.mu.Lock()
		// Time spent syncing isn't a pause between writes. Another write
		// may have started while we waited for the journal.
		if n.gen == gen && n.data == d {
			if n.signal.Before(n.wrote) {
				n.signal = time.Now()
			}
			if sync {
				d.unsynced = false
			}
			f.changedHere(n)
		}
		f.mu.Unlock()
	}
	return err
}
