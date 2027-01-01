package vfs

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"iter"
	"math/bits"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/merge"
	"github.com/bonito-labs/drive/internal/mount/fsys"
	"github.com/bonito-labs/drive/internal/rules"
)

const (
	quietQuick  = 30 * time.Millisecond  // after an ordinary save, see quick
	quietSave   = 200 * time.Millisecond // after a program closed or synced a file
	quietPlace  = 100 * time.Millisecond // after a rename or a new folder
	quietDelete = 400 * time.Millisecond // so that a large delete goes out in one piece
	quietHeld   = 2 * time.Second        // before the files of a refused delete come back
	quietBlank  = 2 * time.Second        // a file that was only made or emptied
	quietOpen   = 15 * time.Second       // no sign that the program is done
	maxGap      = 5 * time.Second
	maxDelete   = time.Minute
	maxOpen     = 10 * time.Minute // a file that never comes to rest goes out as it is
	maxRest     = 5 * time.Second  // between two looks at all that waits

	maxCommitOps   = 500
	maxCommitBytes = 2 << 20
	groupBlocks    = 8
	putsAtOnce     = 4 // of one file

	// How much of a lane is on its way at once, in bytes.
	startRoom  = 16 << 20
	minRoom    = 4 << 20
	maxRoom    = 128 << 20
	minShare   = 512 << 10 // a smaller file counts as this much
	minUploads = 3         // whatever their size
)

func (f *FS) isAppendLog(n *node) bool {
	return len(f.opt.AppendLogs) != 0 && f.appendPath(f.path(n))
}

// due is when a dirty node may be sent.
func (f *FS) due(n *node) time.Time {
	var at time.Time
	switch {
	case n.Gone:
		at = f.deleted.Add(quietDelete)
		if limit := f.deleting.Add(maxDelete); at.After(limit) {
			at = limit
		}
		if own := n.moved.Add(quietPlace); own.After(at) {
			at = own
		}
	case n.Dirty && n.data != nil || n.blank && n.Dirty:
		signaled := !n.signal.Before(n.wrote)
		gap := min(5*n.gap/2, maxGap)
		if signaled && !n.blank && n.writers == 0 && n.quick() {
			if at = n.signal; n.moved.After(at) {
				at = n.moved
			}
			at = at.Add(quietQuick)
			// Frequent stable appends can keep restarting even this short delay.
			if limit := n.since.Add(maxOpen); at.After(limit) && f.isAppendLog(n) {
				at = limit
			}
			break
		}
		switch {
		case n.tracked && n.writers == 0:
			at = n.wrote.Add(quietPlace)
		case n.tracked && signaled:
			at = n.signal.Add(max(gap, time.Second))
		case signaled:
			at = n.signal.Add(max(gap, quietSave))
		case n.blank:
			at = n.wrote.Add(quietBlank)
		default:
			at = n.wrote.Add(quietOpen)
		}
		if limit := n.since.Add(maxOpen); at.After(limit) {
			at = limit
		}
		if own := n.moved.Add(quietPlace); own.After(at) {
			at = own
		}
	default:
		at = n.moved.Add(quietPlace)
	}
	if n.retry.After(at) {
		at = n.retry
	}
	return at
}

// quick says that a small file was saved under a name that will stay, by a
// program that does not save it all the time. The pauses that others get keep
// the steps of a save out of the history.
func (n *node) quick() bool {
	return 5*n.gap/2 <= quietQuick && n.size() <= 1<<20 && n.wrote.Sub(n.pushed) > quietSave && !passing(n.Name) &&
		(n.ID == "" || n.Name == n.RName)
}

// passing says that a program may have made the name for a moment only.
func passing(name string) bool {
	low := strings.ToLower(name)
	return strings.ContainsAny(low[:1], ".~#$") || strings.HasSuffix(low, "~") || strings.Contains(low, ".tmp") || strings.Contains(low, ".sb-") ||
		strings.Trim(low, "0123456789") == "" ||
		slices.Contains([]string{".bak", ".old", ".orig", ".new", ".temp", ".swp", ".part", ".partial", ".download", ".crdownload"}, path.Ext(low))
}

// prepared is content that the server can take: small and inline, or as blocks it holds.
type prepared struct {
	gen     uint64
	content api.Content
	cid     string
	exec    bool
}

// item is one operation on its way and what it was made from.
type item struct {
	n    *node
	id   string
	op   api.Op
	gen  uint64
	cid  string
	made *fused // the merged edit that this was made from, if the content sent has what others wrote since
	own  []byte // the content without that
	temp bool   // a stop on the way, to let two entries swap names

	session string // as planned under f.mu, even if another edit follows
}

// push sends local changes until the FS closes.
func (f *FS) push() {
	defer f.wg.Done()
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-f.ctx.Done():
			return
		case <-f.wake:
			f.mu.Lock()
			f.look = time.Time{}
			f.mu.Unlock()
		case <-f.edits:
		case <-timer.C:
		}
		next := f.round()
		timer.Reset(next)
	}
}

// round sends what is due and returns when to look again.
func (f *FS) round() time.Duration {
	for f.ctx.Err() == nil {
		if wait := max(f.line.wait(), time.Until(f.rest)); wait > 0 {
			return wait
		}
		sent, next, err := f.send(f.ctx)
		if err != nil {
			if f.trouble(err); !transient(err) {
				f.opt.Log("sending changes failed: %v", err)
				f.pause = min(max(2*f.pause, time.Second), time.Minute)
				f.rest = time.Now().Add(f.pause)
				f.current.Store(false) // look first whether the drive is still there
				nudge(f.prod)
			}
			continue
		}
		f.pause = 0
		if !sent {
			return min(next, maxRest)
		}
	}
	return time.Hour
}

func (f *FS) send(ctx context.Context) (sent bool, next time.Duration, err error) {
	f.order.Lock()
	defer f.order.Unlock()
	now := time.Now()
	f.mu.Lock()
	next = time.Hour
	if !f.current.Load() || len(f.pendingDeletes()) > 0 {
		f.mu.Unlock()
		nudge(f.prod)
		return false, next, nil
	}
	if wait := f.untilLook(now); wait > 0 {
		f.mu.Unlock()
		return false, wait, nil
	}
	f.look = time.Time{}
	for _, h := range f.withdrawals {
		if due, ok := f.restoredSave(h); ok {
			// Give the restored file one turn to reclaim its own request.
			if !now.Before(due) {
				h.restored = false
			}
			next = min(next, max(0, due.Sub(now)))
			continue
		}
		if !now.Before(h.next) {
			f.mu.Unlock()
			return true, 0, f.withdrawSave(ctx, h)
		}
		next = min(next, h.next.Sub(now))
	}
	tied := len(f.withdrawals) > 0
	var ready, large []*node
	for _, n := range f.dirty {
		tied = tied || f.tied(n)
		if n.MoveFrom != nil && f.changedSource(n, now) {
			f.placeShadows()
			f.stir()
			f.unlock()
			return true, 0, nil
		}
		// A parent may have moved without changing this entry's revision.
		if n.Gone && n.WithdrawPath != "" && f.label(n) != n.WithdrawPath {
			f.unbury(n, now)
			f.placeShadows()
			f.stir()
			f.unlock()
			return false, 0, nil
		}
		if !f.isDirty(n) { // the folder it was moved to is where the server has it now
			f.mark(n, now)
			f.stir()
			continue
		}
		if n.prep != nil && !n.usable(n.prep, now) {
			n.prep = nil
		}
		if n.Gone && n.Each && n.Hold == "" {
			for _, c := range f.dirty {
				if c.Gone && c.Hold != "" && c.RParent == n.ID {
					n.Hold = c.Hold
					f.save(n)
					break
				}
			}
		}
		// A failed write blocks its content. A move can still free the old name.
		torn := n.Dirty && len(n.Torn) > 0 && !n.Gone
		if n.Hold != "" || torn && (n.ID == "" || n.Lost || !n.shown() || f.placed(n)) {
			continue
		}
		if m := f.keeps(n); m != nil {
			if !m.uploads && now.After(m.retry) {
				m.uploads = true
				f.wg.Add(1)
				go f.keepHere(n, m)
			}
			continue
		}
		if wait := f.due(n).Sub(now); wait > 0 {
			next = min(next, wait)
			continue
		}
		if n.large() {
			if !n.uploads {
				n.queued = true
				large = append(large, n)
			}
			// Its place may still have to change.
			if n.ID == "" || n.Lost || f.placed(n) || !n.shown() {
				continue
			}
		}
		ready = append(ready, n)
	}
	f.queue(large, now)
	if len(ready) == 0 {
		if !tied {
			f.look = now.Add(min(next, maxRest))
		}
		f.mu.Unlock()
		return false, next, nil
	}
	slices.SortFunc(ready, func(a, b *node) int { return cmp.Or(a.since.Compare(b.since), cmp.Compare(a.Ino, b.Ino)) })
	items := f.plan(ready)
	f.mu.Unlock()

	items, err = f.fill(ctx, items)
	if err != nil || len(items) == 0 {
		return false, next, err
	}
	return true, 0, f.commit(ctx, items)
}

// untilLook is how long nothing can be due. Going over all that waits for each
// change would make a large delete take the square of its size.
func (f *FS) untilLook(now time.Time) time.Duration {
	for _, n := range f.recent {
		switch {
		case f.dirty[n.Ino] != n:
		case f.tied(n):
			f.look = time.Time{}
		case f.due(n).Before(f.look):
			f.look = f.due(n)
		}
	}
	f.recent = map[fsys.Ino]*node{}
	return f.look.Sub(now)
}

// tied says that a change to another node can decide what happens to n.
func (f *FS) tied(n *node) bool {
	return n.MoveFrom != nil || n.WithdrawPath != "" || f.keeps(n) != nil
}

// large says whether the content has to be on the server before its commit.
func (n *node) large() bool {
	return n.Dirty && !n.Gone && len(n.Torn) == 0 && n.prep == nil && (n.size() > api.MaxInline || n.data == nil && n.size() > 0)
}

// lane holds the uploads that have about the same number of bytes left to send.
// They share the line, so with all of them on their way at once none arrives
// for a long time. A file never waits for one that is much larger or smaller.
type lane struct {
	uploads    int
	busy, room int64 // bytes
	waiting    []waiter
}

type waiter struct {
	n    *node
	size int64
}

// queue lines up all uploads that are due, the smallest first, so that none
// arrives later than if they all shared the line.
func (f *FS) queue(large []*node, now time.Time) {
	for i := range f.lanes {
		f.lanes[i].waiting = nil
	}
	for _, n := range large {
		size := n.toSend()
		l := &f.lanes[bits.Len64(uint64(size))/2]
		l.waiting = append(l.waiting, waiter{n, size})
	}
	for i := range f.lanes {
		l := &f.lanes[i]
		slices.SortFunc(l.waiting, func(a, b waiter) int {
			return cmp.Or(cmp.Compare(a.size, b.size), a.n.since.Compare(b.n.since), cmp.Compare(a.n.Ino, b.n.Ino))
		})
		f.startUploads(l, now)
	}
}

// startUploads starts what the lane has room for. The caller holds f.mu.
func (f *FS) startUploads(l *lane, now time.Time) {
	for len(l.waiting) > 0 {
		n, size := l.waiting[0].n, min(l.waiting[0].size, putsAtOnce*api.BlockSize)
		// It may have changed since the pusher looked.
		if f.dirty[n.Ino] == n && n.large() && !n.uploads && n.Hold == "" && f.keeps(n) == nil && !f.due(n).After(now) {
			if size > 0 {
				size = max(size, minShare)
			}
			if l.uploads >= minUploads && l.busy+size > cmp.Or(l.room, startRoom) {
				return
			}
			l.uploads++
			l.busy += size
			n.uploads, n.queued = true, false
			f.wg.Add(1)
			go f.upload(n, l, size)
		}
		l.waiting = l.waiting[1:]
	}
}

// fit adapts the room to the line after a group of blocks. If the group took
// little longer than its round trips alone, more uploads fit beside it. The
// server cuts off a request that brings nothing for 10 s or less than 16 KB/s,
// so on a slow line there must be few.
func (l *lane) fit(sent int64, trip, took time.Duration) {
	rounds := (sent + putsAtOnce*api.BlockSize - 1) / (putsAtOnce * api.BlockSize)
	limit := min(max(40*trip, time.Second), 8*time.Second) * time.Duration(rounds)
	change := min(limit.Seconds()/took.Seconds()-1, 2) // of what was sent
	if change > 0 && len(l.waiting) == 0 {
		return
	}
	room := cmp.Or(l.room, startRoom) + int64(change*float64(max(sent, minShare)))
	l.room = min(max(room, minRoom), maxRoom)
}

type slot struct{ parent, name string }

// plan orders the changes of the ready nodes so that each one works on what the
// earlier ones leave: a folder before what goes in it, a name freed before it is
// taken. What depends on something that is not ready waits.
func (f *FS) plan(ready []*node) []item {
	var out []item
	leaving := map[slot]*node{}
	wait := map[string]bool{}
	var movers []*node
	for _, n := range f.dirty {
		// Moving the folder first would invalidate the original path
		// required by a guarded delete recovered after a lost answer.
		if n.Gone && n.WithdrawPath != "" {
			for p := f.byID[n.RParent]; p != nil && p != f.root; p = f.byID[p.RParent] {
				wait[p.ID] = true
			}
		}
		if n.ID != "" && !n.Lost && (n.Gone || n.shown() && !f.placed(n)) {
			leaving[slot{n.RParent, fold(n.RName)}] = n
			if !n.Gone {
				movers = append(movers, n)
			}
		}
	}
	aside := map[*node]bool{} // moved to a name in between
	done := map[*node]bool{}  // where the server will have them in the right place
	var settled func(*node) bool
	settled = func(p *node) bool {
		for ; p != f.root; p = f.nodes[p.Parent] {
			if p == nil || !done[p] && !f.placed(p) {
				return false
			}
		}
		return true
	}
	free := func(n *node) bool {
		p := f.nodes[n.Parent]
		if p.ID == "" {
			return true
		}
		there := leaving[slot{p.ID, fold(n.Name)}]
		return there == nil || there == n || done[there]
	}
	// covered says whether deleting a folder takes n along.
	covered := func(n *node) bool {
		for up := f.byID[n.RParent]; up != nil && up != f.root; up = f.byID[up.RParent] {
			if up.Gone && !up.Each {
				return true
			}
		}
		return false
	}
	emptied := func(folder *node) bool {
		if f.seq < f.acked {
			return false
		}
		for _, m := range movers {
			if !done[m] && !aside[m] && f.within(m, folder) {
				return false
			}
		}
		for _, n := range f.dirty {
			if f.keeps(n) != nil && f.within(n, folder) {
				return false
			}
		}
		if folder.Each {
			for _, n := range f.dirty {
				if n.Gone && n.RParent == folder.ID && !done[n] {
					return false
				}
			}
		}
		return true
	}

	pending := slices.Clone(ready)
	if len(wait) > 0 {
		pending = slices.DeleteFunc(pending, func(n *node) bool { return n.Folder && !n.Gone && wait[n.ID] })
	}
	// A folder that was not worth sending is needed once something goes in it.
	for _, n := range ready {
		if !n.Gone && !n.Lost && !f.placed(n) {
			for p := f.nodes[n.Parent]; p != nil && p != f.root; p = f.nodes[p.Parent] {
				if p.ID == "" && p.Quiet {
					p.Quiet = false
					f.mark(p, time.Now())
					if !slices.Contains(pending, p) {
						pending = append(pending, p)
					}
				}
			}
		}
	}

	for progress := true; progress && len(pending) > 0; {
		progress = false
		rest := pending[:0]
		for _, n := range pending {
			ops, again := f.steps(n, done, settled, free, covered, emptied)
			out = append(out, ops...)
			progress = progress || len(ops) > 0 && !again
			if again {
				rest = append(rest, n)
			}
		}
		pending = rest
		if !progress {
			// What is left may want to trade names. One of them steps aside.
			for _, n := range pending {
				if n.Gone || n.Lost || !n.shown() || f.placed(n) || !settled(f.nodes[n.Parent]) {
					continue
				}
				there := leaving[slot{f.nodes[n.Parent].ID, fold(n.Name)}]
				if there == nil || !slices.Contains(pending, there) {
					continue
				}
				to := strings.TrimPrefix(f.serverFolder(there)+"/"+swapName+api.NewKey(), "/")
				if there.Gone { // what moves out of that folder has to go first
					i := slices.IndexFunc(movers, func(m *node) bool { return !done[m] && !aside[m] && f.within(m, there) })
					if i < 0 {
						continue
					}
					there = movers[i]
				}
				if aside[there] || strings.HasPrefix(there.RName, swapName) {
					continue
				}
				delete(leaving, slot{there.RParent, fold(there.RName)})
				aside[there] = true
				out = append(out, item{n: there, id: there.ID, temp: true, op: api.Op{Kind: api.OpMove, ID: there.ID, Base: there.RRev, To: to}})
				progress = true
				break
			}
		}
	}
	return f.chunk(out)
}

const swapName = ".bonito-swap-"

// within says whether the server has n somewhere below a folder.
func (f *FS) within(n, folder *node) bool {
	for up := f.byID[n.RParent]; up != nil && up != f.root; up = f.byID[up.RParent] {
		if up == folder {
			return true
		}
	}
	return false
}

// serverFolder is the path on the server of the folder that has the entry there.
func (f *FS) serverFolder(n *node) string {
	var parts []string
	for up := f.byID[n.RParent]; up != nil && up != f.root; up = f.byID[up.RParent] {
		parts = append(parts, up.RName)
	}
	if f.prefix != "" {
		parts = append(parts, f.prefix)
	}
	slices.Reverse(parts)
	return strings.Join(parts, "/")
}

// steps returns the operations a node needs that can go now, and whether more remain.
func (f *FS) steps(n *node, done map[*node]bool, settled, free, covered, emptied func(*node) bool) (out []item, again bool) {
	if n.Gone {
		if covered(n) {
			return nil, false
		}
		base := n.RRev
		if n.Folder {
			if !emptied(n) {
				return nil, true
			}
			base = f.seq
		}
		// A parent can move between planning and commit without
		// changing the entry's revision. Check its path on the drive.
		source := n.WithdrawPath
		if source == "" && n.RParent != api.RootID {
			source = f.label(n)
		}
		done[n] = true
		return []item{{n: n, id: n.ID, op: api.Op{Kind: api.OpDelete, ID: n.ID, Path: source, Base: base}}}, false
	}
	put := func(op api.Op) item {
		op.Kind, op.Base, op.OnConflict, op.Exec = api.OpPut, n.Base, api.Copy, n.exec()
		mtime := stamp(n.MTime).UTC()
		op.ModTime = &mtime
		gen := n.gen
		if n.prep != nil {
			gen = n.prep.gen
		}
		return item{n: n, id: n.ID, gen: gen, op: op}
	}
	content := n.Dirty && !n.Folder && len(n.Torn) == 0 && (n.prep != nil || n.size() <= api.MaxInline && (n.data != nil || n.size() == 0))
	parent := f.nodes[n.Parent]
	switch {
	case n.Lost || n.ID != "" && !n.shown():
		// Bring it back where it was. Its place is settled after that.
		if !content {
			return nil, false
		}
		return []item{put(api.Op{ID: n.ID})}, false
	case parent == nil:
		return nil, false
	case n.ID == "":
		if !settled(parent) || !free(n) {
			return nil, true
		}
		done[n] = true
		if n.Folder {
			return []item{{n: n, op: api.Op{Kind: api.OpMkdir, Path: f.path(n)}}}, false
		}
		if !content {
			return nil, false
		}
		it := put(api.Op{Path: f.path(n)})
		it.op.Base = 0
		return []item{it}, false
	}
	if f.placed(n) {
		if content {
			out = append(out, put(api.Op{ID: n.ID}))
		}
		return out, false
	}
	if !settled(parent) || !free(n) {
		return nil, true
	}
	move := api.Op{Kind: api.OpMove, ID: n.ID, Base: n.RRev, To: f.path(n)}
	if n.MoveFrom != nil {
		// An earlier folder move changes the guarded source path.
		// Wait for its answer before planning the child.
		for up := f.byID[n.RParent]; up != nil && up != f.root; up = f.byID[up.RParent] {
			if done[up] {
				return nil, false
			}
		}
		move.Path = n.MoveFrom.Path
	}
	done[n] = true
	out = append(out, item{n: n, id: n.ID, op: move})
	if content {
		out = append(out, put(api.Op{ID: n.ID}))
	}
	return out, false
}

// chunk takes the operations that go in the first commit. A commit has only one
// session. Deletes go apart because a person may have to approve them.
func (f *FS) chunk(items []item) []item {
	if len(items) > 0 && time.Now().Before(f.alone) {
		items = items[:1]
	}
	total := int64(0)
	for i := range items {
		it := &items[i]
		it.session = it.n.Session
		if it.op.Kind == api.OpMove {
			it.session = it.n.MoveSession
		}
		if it.session != items[0].session {
			return items[:i]
		}
		if it.op.Kind == api.OpPut && it.n.size() <= api.MaxInline {
			total += it.n.size()
		}
		if i == maxCommitOps || total > maxCommitBytes && i > 0 || (it.op.Kind == api.OpDelete) != (items[0].op.Kind == api.OpDelete) {
			return items[:i]
		}
	}
	return items
}

// fill adds the content to the puts, and drops those that changed meanwhile
// together with what follows them.
func (f *FS) fill(ctx context.Context, items []item) ([]item, error) {
	for i := range items {
		it := &items[i]
		if it.op.Kind != api.OpPut {
			continue
		}
		f.mu.Lock()
		p, current := it.n.prep, f.stands(*it)
		f.mu.Unlock()
		if !current {
			return items[:i], nil
		}
		if p == nil || p.gen != it.gen {
			var err error
			if p, err = f.inline(ctx, *it); err != nil {
				if api.CodeOf(err) == api.CodeUnavailable {
					return nil, err
				}
				f.blame(it.n, err, time.Minute)
				return items[:i], nil
			}
			if p == nil {
				return items[:i], nil
			}
			it.gen, it.op.Exec = p.gen, p.exec
		}
		content := p.content
		it.op.Content, it.cid = &content, p.cid
		if handled, err := f.appendLog(ctx, it); err != nil {
			return nil, err
		} else if handled {
			continue
		}
		if err := f.fuse(ctx, it); err != nil {
			return nil, err
		}
	}
	return items, nil
}

// fuse handles a save that was made from an edit which the server merged, by a
// program that does not know the merged text. The server has no revision with
// only that edit. It would keep an edit that is undone, and take what was
// added before for an addition of someone else.
func (f *FS) fuse(ctx context.Context, it *item) error {
	f.mu.Lock()
	was, name := it.n.fused, it.n.RName
	v := view{cid: it.n.RCID, src: it.n.ID, rev: it.n.RRev, size: it.n.RSize}
	f.mu.Unlock()
	own := it.op.Content.Inline
	if was == nil || it.op.Base != was.rev || own == nil || !merge.Can(name, v.size) {
		return nil
	}
	undone := it.cid == was.cid
	if !undone && !adds(was.edit, own) {
		return nil
	}
	ctx, cancel := f.patience(ctx)
	defer cancel()
	now := make([]byte, v.size)
	_, err := f.readView(ctx, v, now, 0)
	if api.CodeOf(err) == api.CodeUnavailable {
		return err
	}
	if err == nil {
		text, ok := merge.Merge(name, was.edit, now, own)
		replay := !ok && !undone
		if replay {
			text, ok = was.continueAppend(name, now, own)
		}
		if ok && len(text) <= api.MaxInline {
			if replay {
				if limit := f.maxFile(); limit > 0 && int64(len(text)) > limit {
					return nil
				}
				// A further change needs a fresh check against the new head.
				it.op.OnConflict = api.Refuse
			}
			it.op.Base, it.made, it.own = v.rev, was, own
			it.op.Content = &api.Content{Size: int64(len(text)), Inline: text}
			return nil
		}
	}
	if undone {
		it.op.Base = 0 // a copy of its own
	}
	return nil
}

// continueAppend handles another append while the previous one was in flight.
// A peer may have added lines both before and after ours, so the combined file
// no longer starts with the editor's version. Recover the peer's side only if
// replaying the first merge from the original base gives exactly today's file.
func (was *fused) continueAppend(name string, now, own []byte) ([]byte, bool) {
	size := was.baseSize
	if size <= 0 || size >= int64(len(was.edit)) || len(now) <= len(was.edit) || len(now) > api.MaxInline ||
		len(own) <= len(was.edit) || !bytes.HasPrefix(own, was.edit) {
		return nil, false
	}
	base, left := was.edit[:size], was.edit[size:]
	if base[len(base)-1] != '\n' || left[len(left)-1] != '\n' || now[len(now)-1] != '\n' || own[len(own)-1] != '\n' ||
		api.HashBlock(base) != was.cid || !bytes.HasPrefix(now, base) {
		return nil, false
	}
	peer := bytes.Clone(base)
	for line := range bytes.Lines(now[size:]) {
		if bytes.HasPrefix(left, line) {
			left = left[len(line):]
		} else {
			peer = append(peer, line...)
		}
	}
	if len(left) != 0 {
		return nil, false
	}
	first, ok := merge.Merge(name, base, peer, was.edit)
	if !ok || !bytes.Equal(first, now) {
		return nil, false
	}
	text, ok := merge.Merge(name, base, peer, own)
	return text, ok && adds(now, text) && adds(own, text)
}

// adds says whether every line of a is in b, in the same order.
func adds(a, b []byte) bool {
	next, stop := iter.Pull(bytes.Lines(b))
	defer stop()
	for line := range bytes.Lines(a) {
		for {
			got, ok := next()
			if !ok {
				return false
			}
			if bytes.Equal(got, line) {
				break
			}
		}
	}
	return true
}

// stands says whether an operation is still what its file needs. The file may
// have become incomplete or local-only since the plan was made.
func (f *FS) stands(it item) bool {
	n := it.n
	return n.Session == it.session && f.isDirty(n) && !n.Private && len(n.Torn) == 0 && n.ID == it.id && (it.op.Path == "" || n.shown() && f.path(n) == it.op.Path)
}

// inline reads a small file whole. A new save may have started since planning,
// even before we took the read lock. Give it its usual time to finish.
func (f *FS) inline(ctx context.Context, it item) (*prepared, error) {
	n := it.n
	n.io.RLock()
	defer n.io.RUnlock()
	f.mu.Lock()
	gen, exec := n.gen, n.exec()
	// A stable NFS write signals each chunk, even part of a log record.
	wait := n.signal.Before(n.wrote) || f.isAppendLog(n)
	if n.size() > api.MaxInline || !f.stands(it) || wait && time.Now().Before(f.due(n)) {
		f.mu.Unlock()
		return nil, nil
	}
	v, release, err := f.hold(n)
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	defer release()
	buf := make([]byte, v.size)
	if len(buf) > 0 {
		if got, err := f.readView(ctx, v, buf, 0); err != nil {
			return nil, err
		} else if got < len(buf) {
			return nil, nil
		}
	}
	p := &prepared{gen: gen, exec: exec, content: api.Content{Size: v.size, Inline: buf}}
	var blocks []string
	if len(buf) > 0 {
		blocks = []string{api.HashBlock(buf)}
	}
	p.cid = api.ContentID(v.size, blocks)
	f.remember(p.cid, blocks)
	return p, nil
}

// upload brings the content of a large file to the server, block by block,
// while programs may go on writing it. It ends with a list of blocks that is
// the file as it was at one moment.
func (f *FS) upload(n *node, l *lane, size int64) {
	defer f.wg.Done()
	p, err := f.uploadBlocks(f.ctx, n, l)
	f.mu.Lock()
	n.uploads = false
	l.uploads--
	l.busy -= size
	if err == nil && p != nil && n.usable(p, time.Now()) {
		n.prep = p
	}
	if err == nil && f.current.Load() {
		f.startUploads(l, time.Now()) // the pusher may be waiting for a commit
	}
	f.mu.Unlock()
	if err != nil && f.ctx.Err() == nil {
		if transient(err) {
			f.trouble(err)
			f.mu.Lock()
			n.retry = time.Now().Add(f.line.wait() + 100*time.Millisecond)
			f.mu.Unlock()
		} else {
			f.mu.Lock()
			l.room = minRoom
			f.mu.Unlock()
			f.blame(n, err, time.Minute)
		}
	}
	nudge(f.wake)
}

func (f *FS) uploadBlocks(ctx context.Context, n *node, l *lane) (*prepared, error) {
	f.mu.Lock()
	v, gen := f.viewOf(n), n.gen
	f.mu.Unlock()
	if v.data == nil {
		blocks, err := f.manifest(ctx, v.cid, v.src, v.rev, v.size)
		if err != nil {
			return nil, err
		}
		if err := f.ensure(ctx, v, blocks); err != nil {
			return nil, err
		}
		return &prepared{gen: gen, content: api.Content{Size: v.size, Blocks: blocks}, cid: v.cid}, nil
	}
	d := v.data
	for {
		n.io.RLock()
		f.mu.Lock()
		same := n.data == d && !n.Private && f.isDirty(n)
		gen := n.gen
		f.mu.Unlock()
		if !same {
			n.io.RUnlock()
			return nil, nil
		}
		var todo []int
		patched := false
		for i := range d.blocks {
			if d.blocks[i].here && !d.blocks[i].sent {
				todo = append(todo, i)
			}
			patched = patched || d.blocks[i].parts != nil
		}
		if patched {
			n.io.RUnlock()
			if err := f.mend(ctx, n, d, false); err != nil {
				return nil, err
			}
			continue
		}
		if len(todo) > groupBlocks {
			pieces, err := f.readBlocks(d, todo[:groupBlocks])
			n.io.RUnlock()
			if err == nil {
				err = f.sendBlocks(ctx, n, d, pieces, l)
			}
			if err != nil {
				return nil, err
			}
			continue
		}
		// Few enough to keep in memory, so that programs can go on writing meanwhile.
		pieces, err := f.readBlocks(d, todo)
		var under []string
		if err == nil {
			under, err = f.below(ctx, d)
		}
		size, blocks := d.size, make([]string, len(d.blocks))
		for i := range blocks {
			if blocks[i] = d.blocks[i].hash; err == nil && !d.blocks[i].here {
				blocks[i] = under[i]
			}
		}
		n.io.RUnlock()
		if err == nil {
			err = f.sendBlocks(ctx, n, d, pieces, l)
		}
		if err != nil {
			return nil, err
		}
		for _, p := range pieces {
			blocks[p.i] = p.hash
		}
		cid := api.ContentID(size, blocks)
		f.remember(cid, blocks)
		f.journal.keepManifest(cid, blocks)
		return &prepared{gen: gen, content: api.Content{Size: size, Blocks: blocks}, cid: cid}, nil
	}
}

// usable says whether prepared content can be sent. A file that is written all
// the time goes out as it was a moment ago.
func (n *node) usable(p *prepared, now time.Time) bool {
	return p.gen == n.gen || n.Dirty && n.data != nil && now.Sub(n.since) > maxOpen
}

// keeps returns the file that must have its content here before the entry of n
// can be deleted or get other content.
func (f *FS) keeps(n *node) *node {
	if m := f.nodes[n.Keeps]; m != nil && m.Private && m.shown() && m.away() {
		return m
	}
	return nil
}

// keepHere fetches the content of m, which took a local-only name, before n
// changes its entry on the server.
func (f *FS) keepHere(n, m *node) {
	defer f.wg.Done()
	m.io.Lock()
	_, d, err := f.edit(f.ctx, m.Ino, false, -1)
	m.io.Unlock()
	if err == nil {
		err = f.mend(f.ctx, m, d, true)
	}
	f.mu.Lock()
	m.uploads = false
	switch {
	case err == nil:
	case transient(err) || f.ctx.Err() != nil:
		m.retry = time.Now().Add(f.line.wait() + 100*time.Millisecond)
	default:
		f.opt.Log("cannot fetch %s: %v", f.path(m), err)
		if m.retry = time.Now().Add(time.Minute); api.CodeOf(err) == api.CodeNotFound {
			n.Keeps = 0
			f.save(n)
		}
	}
	f.mu.Unlock()
	nudge(f.wake)
}

// mend makes blocks whole that were changed while the rest of them could not be
// had, or all blocks.
func (f *FS) mend(ctx context.Context, n *node, d *data, all bool) error {
	wants := func(b *block) bool { return b.parts != nil || all && !b.here }
	// The slow part goes to the cache, while programs go on using the file.
	n.io.RLock()
	under, err := f.below(ctx, d)
	want := map[string]int64{}
	for i := range d.blocks {
		if err == nil && wants(&d.blocks[i]) {
			want[under[i]] = api.BlockLen(d.underSize, int64(i))
		}
	}
	n.io.RUnlock()
	if err != nil {
		return err
	}
	for hash, size := range want {
		if err := f.whole(ctx, hash, size, make([]byte, 1), 0); err != nil {
			return err
		}
	}
	n.io.Lock()
	defer n.io.Unlock()
	file, release, err := f.files.open(d.name)
	if err != nil {
		return err
	}
	defer release()
	for i := range d.blocks {
		if wants(&d.blocks[i]) {
			if err := f.bring(ctx, d, file, int64(i)); err != nil {
				return err
			}
		}
	}
	f.mu.Lock()
	if n.data == d {
		f.save(n)
	}
	f.mu.Unlock()
	return f.journal.flush(false)
}

// ensure sends again what the server says it does not have of content it should have.
func (f *FS) ensure(ctx context.Context, v view, blocks []string) error {
	missing, err := f.drive.MissingBlocks(ctx, blocks)
	if err != nil || len(missing) == 0 {
		return err
	}
	for i, hash := range blocks {
		if !slices.Contains(missing, hash) {
			continue
		}
		buf := make([]byte, api.BlockLen(v.size, int64(i)))
		if _, err := f.cache.ReadAt(ctx, hash, int64(len(buf)), buf, 0, f.fetch); err != nil {
			return err
		}
		if err := f.drive.PutBlock(ctx, hash, buf); err != nil {
			return err
		}
	}
	return nil
}

// piece is a block as it was when it was read.
type piece struct {
	i    int
	gen  uint32
	hash string
	buf  []byte
}

// readBlocks reads blocks of the local bytes. The caller holds n.io.
func (f *FS) readBlocks(d *data, which []int) ([]piece, error) {
	file, release, err := f.files.open(d.name)
	if err != nil {
		return nil, err
	}
	defer release()
	pieces := make([]piece, len(which))
	for k, i := range which {
		pieces[k] = piece{i: i, gen: d.blocks[i].gen, buf: make([]byte, api.BlockLen(d.size, int64(i)))}
		if _, err := file.ReadAt(pieces[k].buf, int64(i)*api.BlockSize); err != nil {
			return nil, bare(err)
		}
	}
	return pieces, nil
}

// sendBlocks uploads pieces, and notes which blocks did not change since.
func (f *FS) sendBlocks(ctx context.Context, n *node, d *data, pieces []piece, l *lane) error {
	if len(pieces) == 0 {
		return nil
	}
	var wg sync.WaitGroup
	for k := range pieces {
		wg.Go(func() { pieces[k].hash = api.HashBlock(pieces[k].buf) })
	}
	wg.Wait()
	// Several positions can share one upload. Keep all pieces for the
	// manifest and the per-position generation checks below.
	hashes := make([]string, 0, len(pieces))
	unique := make([]*piece, 0, groupBlocks)
	for k := range pieces {
		p := &pieces[k]
		if !slices.Contains(hashes, p.hash) {
			hashes = append(hashes, p.hash)
			unique = append(unique, p)
		}
	}
	asked := time.Now()
	missing, err := f.drive.MissingBlocks(ctx, hashes)
	if err != nil {
		return err
	}
	trip := time.Since(asked)
	errs := make([]error, len(unique))
	slots := make(chan struct{}, putsAtOnce)
	var bytes int64
	for k, p := range unique {
		if !slices.Contains(missing, p.hash) {
			continue
		}
		bytes += int64(len(p.buf))
		wg.Go(func() {
			slots <- struct{}{}
			errs[k] = f.drive.PutBlock(ctx, p.hash, p.buf)
			<-slots
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return err
	}
	n.io.RLock()
	defer n.io.RUnlock()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range pieces {
		if p.i < len(d.blocks) && d.blocks[p.i].gen == p.gen {
			d.blocks[p.i].hash, d.blocks[p.i].sent = p.hash, true
		}
	}
	if bytes > 0 {
		l.fit(bytes, trip, time.Since(asked))
	}
	return nil
}

func transient(err error) bool {
	var refusal *api.Error
	if !errors.As(err, &refusal) {
		return errors.Is(err, context.DeadlineExceeded)
	}
	switch refusal.Code {
	case api.CodeUnavailable, api.CodeRateLimited, api.CodeInternal, api.CodeUnauthorized:
		return true
	}
	return false
}

// commit sends the items and applies the answer. The caller holds f.order.
func (f *FS) commit(ctx context.Context, items []item) error {
	if len(items) == 1 {
		if handled, err := f.reuseHeldCreate(ctx, items[0]); handled {
			return err
		}
	}
	for _, it := range items {
		if handled, err := f.lookupLostEdit(ctx, it); handled {
			return err
		}
	}
	req := api.CommitRequest{Key: api.NewKey(), Session: items[0].session}
	f.mu.Lock()
	for _, it := range items {
		req.Ops = append(req.Ops, it.op)
		if it.temp {
			it.n.Aside = true
			f.save(it.n)
		}
		if it.op.Kind == api.OpPut {
			n := it.n
			sent := sentFile{Sent: it.cid, SentTime: it.op.ModTime.UTC(), SentBy: req.Session}
			if n.sentFile == sent {
				continue
			}
			n.sentFile = sent
			if n.shown() || n.ID != "" {
				f.save(n)
			}
		}
	}
	if items[0].op.Kind == api.OpDelete {
		req.Deletes = api.GuardHold
	}
	now := time.Now()
	req.SplitRuleHold = rules.SeparateFiles(req, nil)
	f.sending(req, items, now)
	if len(items) == 1 {
		f.noteEdit(req, items[0], now)
	}
	f.mu.Unlock()
	if err := f.journal.flush(false); err != nil {
		f.mu.Lock()
		f.answered() // it was not sent
		f.mu.Unlock()
		return err
	}
	var result api.CommitResult
	var moves map[fsys.Ino]api.Entry
	var err error
	for {
		f.mu.Lock()
		u := f.flight
		req = u.req
		if u.lookup(err != nil) {
			req = api.CommitRequest{Key: u.Key, AnswerFor: u.Hash}
		}
		f.mu.Unlock()
		if req.AnswerFor != nil {
			result, err = f.lookupDeletedFile(ctx, req)
		} else {
			result, err = f.drive.Commit(ctx, req)
		}
		if u.Tree != nil && err != nil && (req.AnswerFor != nil || u.Count > 1 && api.CodeOf(err) == api.CodeHeld) {
			req = api.CommitRequest{Key: u.Key, AnswerFor: u.Hash}
			result, err = f.folderAnswer(ctx, u, err)
		}
		if err == nil && u.Tree != nil {
			moves, err = f.confirmMoves(ctx, u, result)
		}
		if err == nil || !transient(err) {
			break
		}
		f.trouble(err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(f.line.wait()):
		}
	}
	f.fine()
	if req.AnswerFor != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// A recorded batch still needs the ordinary answer handling below:
		// bind surviving edits to their IDs and honor holds from older drives.
		// Without a receipt, replan from the files still here.
		u := f.flight
		recorded := err == nil || u.req.SplitRuleHold && api.CodeOf(err) == api.CodeHeld
		if !recorded || u.Tree == nil && !u.req.SplitRuleHold {
			return f.recovered(ctx, u, result, err)
		}
	}
	if err != nil {
		if ctx.Err() == nil { // closing the mount can leave the answer unknown
			f.mu.Lock()
			var held *api.Error
			if errors.As(err, &held) && held.Code == api.CodeHeld {
				f.rememberHeld(f.flight, held.Hold)
			}
			f.answered()
			f.mu.Unlock()
		}
		return f.refused(ctx, req, items, err)
	}
	now = time.Now()
	f.mu.Lock()
	// For a recovered batch, guard deleted creates by their original path
	// and revision just as on restart. Bind the surviving edits below.
	var gone []bool
	u := f.flight
	if req.AnswerFor != nil || u.Tree != nil && len(u.Gone) != 0 {
		gone = make([]bool, u.Count)
		for _, g := range u.Gone {
			gone[g.Index] = true
		}
		if result.Seq > f.seq && len(result.Results) == u.Count {
			f.takeBack(ctx, u, result)
		}
	}
	f.answered()
	last := map[string]api.Entry{}
	for _, res := range result.Results {
		last[res.Entry.ID] = res.Entry
	}
	for i, it := range items {
		if i < len(result.Results) && (gone == nil || !gone[i]) {
			res := result.Results[i]
			if u.Tree != nil && u.moved(it.n) {
				f.claimMove(it.n, moves[it.n.Ino], u.Sent)
				continue
			}
			res.Entry = withContent(res.Entry, last[res.Entry.ID])
			f.accepted(ctx, it, res, result.Seq, now)
		}
	}
	f.acked = max(f.acked, result.Seq)
	f.placeShadows()
	f.stir()
	f.unlock()
	return f.journal.flush(false)
}

// accepted applies the answer to one operation.
func (f *FS) accepted(ctx context.Context, it item, res api.OpResult, seq int64, now time.Time) {
	n, e := it.n, res.Entry
	switch it.op.Kind {
	case api.OpDelete:
		if m := f.byID[it.id]; m == n {
			f.buried(n, seq)
		} else if m != nil {
			f.lose(m, seq, now)
		}
	case api.OpMkdir:
		if res.Outcome == api.Unchanged && !f.shareNew(it, e, now) {
			return
		}
		n = f.bind(ctx, n, e, now)
		f.made(n, res, now)
	case api.OpMove:
		m := f.byID[it.id]
		if m != nil {
			m.MoveFrom = nil
			if m.Folder && res.Outcome == api.Applied && m.RRev == it.op.Base {
				// Only our own acknowledged move can advance a child's
				// source path. A peer move still fails the original guard.
				from := path.Join(f.serverFolder(m), m.RName) + "/"
				for _, child := range f.dirty {
					g := child.MoveFrom
					if g != nil && strings.HasPrefix(g.Path, from) && f.within(child, m) &&
						g.Path == path.Join(f.serverFolder(child), child.RName) {
						g.Path = e.Path + "/" + strings.TrimPrefix(g.Path, from)
						f.save(child)
					}
				}
			}
		}
		switch {
		case m == nil:
		case m.RCID != e.CID && e.Rev >= m.RRev:
			f.refresh(ctx, m, e, now) // someone changed it at the same time
		default:
			f.located(m, e, now)
			f.mark(m, now)
		}
		if m != nil && !it.temp && res.Outcome == api.Unchanged && f.isDirty(m) {
			m.retry = now.Add(time.Second) // news that explains it is on its way
		}
	case api.OpPut:
		if res.Outcome == api.Copied && res.Copy != nil {
			f.split(ctx, it, e, *res.Copy, now)
			return
		}
		if it.id == "" {
			if res.Outcome == api.Unchanged && !f.sentAs(e, *it.op.ModTime, it.session) && !f.shareNew(it, e, now) {
				return
			}
			n = f.bind(ctx, n, e, now)
			f.made(n, res, now)
		} else if n = f.byID[it.id]; n == nil {
			return
		}
		f.stored(n, it, e, now)
	}
}

// A retry of a successful create gets its original answer. An unchanged
// result can instead be someone else's identical file or folder. Share it
// only if nothing here would edit, move or delete their entry.
func (f *FS) shareNew(it item, e api.Entry, now time.Time) bool {
	n, dir := it.n, f.byID[e.Parent]
	if n.ID == "" && !n.Private && dir != nil && n.Parent == dir.Ino && fold(n.Name) == fold(e.Name) && (n.Folder || n.gen == it.gen) {
		f.respell(n, e.Name)
		return true
	}
	if f.byID[e.ID] == nil {
		f.arrive(e, now)
	}
	if n.shown() {
		f.mark(n, now)
	}
	return false
}

// made notes that this computer made the entry of n.
func (f *FS) made(n *node, res api.OpResult, now time.Time) {
	if res.Outcome == api.Applied && n.ID == res.Entry.ID {
		n.Mine = now.UnixNano()
		f.mark(n, now)
	}
}

// located takes over place and revision, not content.
func (f *FS) located(n *node, e api.Entry, now time.Time) {
	if e.Rev < n.RRev {
		return
	}
	if n.Rev == n.RRev && n.CID == e.CID {
		if n.read == n.Rev {
			n.read = e.Rev
		}
		n.Rev = e.Rev
	}
	if n.Dirty && n.Base == n.RRev && n.RCID == e.CID {
		n.Base = e.Rev
	}
	n.remote(e)
}

// bind ties a new node to the entry that the server made for it.
func (f *FS) bind(ctx context.Context, n *node, e api.Entry, now time.Time) *node {
	other := f.byID[e.ID]
	if other == n {
		n.remote(e)
		f.mark(n, now)
		return n
	}
	if !n.shown() || n.ID != "" || n.Private {
		// It was removed, replaced or became another entry while the answer was on its way.
		if other != nil {
			return other
		}
		if p := f.nodes[n.Parent]; n.ID == "" && p == nil {
			if dir := f.byID[e.Parent]; dir != nil && !n.Folder {
				if next := dir.children[fold(e.Name)]; next != nil && next.ID == "" && !next.Folder {
					next.remote(e)
					next.Base = e.Rev
					f.byID[e.ID] = next
					f.mark(next, now)
					return next
				}
			}
		}
		// A late success needs the same guard as a recovered reply,
		// including the drive's approval check for a shared create.
		t := f.newNode(rec{Session: f.opt.Session, Folder: n.Folder, Gone: true, Mode: n.Mode, WithdrawPath: e.Path})
		t.remote(e)
		t.moved = now
		f.byID[e.ID] = t
		f.mark(t, now)
		return t
	}
	for up := f.nodes[n.Parent]; up != nil && n.Folder; up = f.nodes[up.Parent] {
		if up == other { // it was moved into the folder that the server found there
			f.mark(n, now)
			return other
		}
	}
	if other != nil {
		if other.shown() {
			f.unhook(other, now)
		}
		if n.Folder && other.Folder {
			f.hand(other, n)
			f.absorb(n, other, now)
		} else {
			f.forget(other)
		}
	}
	n.remote(e)
	f.byID[e.ID] = n
	f.mark(n, now)
	return n
}

// stored notes that the server has the content of a put.
func (f *FS) stored(n *node, it item, e api.Entry, now time.Time) {
	if e.Rev < n.RRev {
		return
	}
	// A save can succeed without another hold when a rule is lifted.
	// Retire only the earlier held edit of this entry, before mark drops it.
	if h := n.Edit; h != nil && h.Hold != "" && !n.Lost && it.id != "" && it.id == e.ID {
		if n.ruled != nil && n.ruled.Key == h.Key {
			n.ruled = nil
		}
		f.withdrawEdit(n)
	}
	// A put by ID can be the first news of a peer move. The feed
	// will skip that revision once we record the answer here.
	moved := n.movedElsewhere(e)
	follow := moved && f.placed(n)
	n.remote(e)
	n.Lost, n.fused = false, nil
	same := n == it.n && n.gen == it.gen
	switch {
	case n.Gone:
		if moved || e.CID != it.cid && !n.Folder {
			// The unlink preceded news of the move or merged content.
			n.Gone, n.Each, n.Base = false, false, 0
			n.show(now)
			f.shadows[n.Ino] = n
		}
	case e.CID != it.cid: // merged
		n.Mine = 0
		made := &fused{rev: it.op.Base, cid: n.CID, baseSize: n.Size}
		if c := it.op.Content; c != nil {
			made.edit = c.Inline
		}
		if it.made != nil {
			made = &fused{it.made.rev, it.made.cid, it.made.baseSize, it.own}
		}
		if made.edit != nil && (it.made != nil || made.rev == n.Rev) {
			n.fused = made
		}
		if same {
			seen := cmp.Or(made.rev, n.Rev)
			if n.read == unread {
				seen = unread
			}
			if n.answering(now) && made.edit != nil {
				n.old, n.oldAttr, n.oldTime = &view{rev: seen, size: int64(len(made.edit)), inline: made.edit}, n.attr(), n.MTime
				time.AfterFunc(readTime, func() { f.tryLate(n) })
			}
			n.Dirty = false
			n.read = seen
			n.outdate()
			f.dropData(n)
			n.asked = time.Time{} // what programs know is the edit, and not what it was made from
			n.show(now)
			n.read, n.swapped = seen, now
			f.event(fsys.Event{Ino: n.Ino})
		}
	case same:
		n.Dirty = false
		n.CID, n.Size, n.Src, n.Rev = e.CID, e.Size, e.ID, e.Rev
		n.Base = e.Rev
		if n.read != unread { // it came under another name meanwhile
			n.read = e.Rev
		}
		if n.data != nil && n.data.parts() != nil {
			f.dropData(n)
		}
	default:
		// More was written meanwhile, on top of what was sent.
		if n.Dirty {
			n.Base, n.since = e.Rev, now
		}
	}
	if n == it.n && n.Dirty && !n.Gone {
		// Even after a merge, the earlier save has its own revision.
		// Only changes made through this mount remain on top of it.
		n.Session = f.opt.Session
	}
	n.prep = nil
	if !n.Dirty && !n.Gone && n.CID != n.RCID {
		f.renew(n, now)
	}
	if follow {
		f.followPlace(n, now)
	}
	n.sentFile, n.problem, n.failures, n.pushed = sentFile{}, "", 0, now
	f.mark(n, now)
}

// split handles content that could not be merged. The node a program may have
// open goes on as the copy, and the file itself shows what others wrote.
func (f *FS) split(ctx context.Context, it item, e, copied api.Entry, now time.Time) {
	n := it.n
	if it.id == "" && (!n.shown() || n.ID != "" || n.Private) {
		// Nothing is left here of what was sent, see bind.
		if f.byID[e.ID] == nil {
			f.arrive(e, now)
		}
		f.bind(ctx, n, copied, now)
		f.placeShadows()
		return
	}
	dir := f.nodes[n.Parent]
	stay := n.shown() && (f.placed(n) || n.ID == "" && dir != nil && dir.ID == e.Parent && fold(n.Name) == fold(e.Name))
	if it.id != "" && f.byID[it.id] != n {
		// Another save took the entry over while this one was on its way.
		if f.byID[copied.ID] == nil {
			f.arrive(copied, now)
		}
		return
	}
	there := f.byID[e.ID]
	if n.ID != "" {
		delete(f.byID, n.ID)
	}
	if there == n || there == nil {
		there = f.newNode(rec{Mode: n.Mode, Changed: now.UnixNano()})
		there.remote(e)
		there.show(now)
		there.unseen(now)
		f.byID[e.ID] = there
		f.shadows[there.Ino] = there
	}
	n.ID = ""
	other := f.byID[copied.ID]
	reused := other != nil && other != n
	switch {
	case reused && it.id == "" && !stay:
		// The existing copy keeps its name. The rename here still needs its own entry.
		n.sentFile = sentFile{}
		f.mark(n, now)
	case reused && n.gen == it.gen:
		// The same content was kept before.
		f.unhook(n, now)
		f.orphan(ctx, n, now)
	case reused:
		if dir != nil {
			f.unhook(n, now)
			f.attach(n, dir, f.freeName(dir, n.Name), now)
		}
		n.Base = 0
		f.mark(n, now)
	default:
		if stay {
			f.event(fsys.Event{Parent: n.Parent, Name: n.Name})
			f.unhook(n, now)
		}
		n.remote(copied)
		f.byID[copied.ID] = n
		if !n.shown() && !f.settleRemote(n, now) {
			f.shadows[n.Ino] = n
		}
		f.stored(n, it, copied, now)
	}
	f.placeShadows()
	f.markNews(there, now)
	f.opt.Log("kept a conflict copy: %s", copied.Path)
}

// buried removes a deleted entry and everything the server had in it.
func (f *FS) buried(t *node, seq int64) {
	if t.Folder {
		for _, n := range f.dirty {
			switch {
			case n.RParent != t.ID || n == t || n.ID == "":
			case n.Gone:
				f.buried(n, seq)
			default:
				f.lose(n, seq, time.Now())
			}
		}
	}
	f.withdrawEdit(t)
	t.Gone, t.Each, t.Dead = false, false, seq
	delete(f.dirty, t.Ino)
	if seq <= f.seq {
		f.forget(t)
		return
	}
	f.dead[t.Ino] = t
	f.save(t)
}

// lose notes that the server deleted an entry that has a use here again.
func (f *FS) lose(n *node, seq int64, now time.Time) {
	if n.Folder && !n.shown() {
		f.vanishFolder(f.ctx, n, now)
		return
	}
	if !n.Dirty {
		n.Session = n.MoveSession
	}
	n.Lost, n.Dirty, n.RRev = true, !n.Folder, max(n.RRev, seq)
	if n.Folder {
		delete(f.byID, n.ID)
		n.ID, n.Lost, n.RParent, n.RName, n.RRev = "", false, "", "", 0
	}
	f.mark(n, now)
}

// refused handles a commit of which nothing was applied.
func (f *FS) refused(ctx context.Context, req api.CommitRequest, items []item, err error) error {
	var refusal *api.Error
	if !errors.As(err, &refusal) || refusal.Op < 0 || refusal.Op >= len(items) {
		return err
	}
	now := time.Now()
	if refusal.Code == api.CodeHeld {
		if slices.ContainsFunc(items, func(it item) bool { return it.op.Kind != api.OpDelete }) {
			f.keepRuled(ctx, req, items, refusal, now)
			return f.journal.flush(false)
		}
		f.keepHeld(items, refusal, now)
		return nil
	}
	if refusal.Code == api.CodeRetryEach && len(items) > 1 {
		f.mu.Lock()
		f.alone = now.Add(time.Minute) // most of them wait for nobody
		f.mu.Unlock()
		return f.journal.flush(false)
	}
	it := items[refusal.Op]
	n := it.n
	f.mu.Lock()
	n.failures++
	tries := n.failures
	f.mu.Unlock()
	switch refusal.Code {
	case api.CodeMissing:
		f.mu.Lock()
		n.prep = nil
		if n.data != nil {
			for i := range n.data.blocks {
				b := &n.data.blocks[i]
				if slices.Contains(refusal.Blocks, b.hash) {
					b.sent = false
				}
			}
		}
		f.mu.Unlock()
	case api.CodeKeyReused:
	case api.CodeStale, api.CodeNotFound:
		// The news explains it.
		f.order.Unlock()
		err := f.catchUp(ctx)
		f.order.Lock()
		if err != nil {
			return err
		}
		f.mu.Lock()
		if refusal.Code == api.CodeStale && it.op.Kind == api.OpPut && it.op.OnConflict == api.Refuse && n.RRev > it.op.Base {
			// Another appender advanced the log. Rebuild from that revision.
			n.failures, tries = 0, 0
		}
		if n.Gone && n.Folder {
			n.Each = true
			f.save(n)
		}
		switch {
		case it.op.Kind == api.OpMove && tries > 3:
			f.putBack(n, now)
		case refusal.Code == api.CodeNotFound && it.op.Kind == api.OpDelete && f.byID[it.id] == n:
			f.buried(n, f.seq)
		case refusal.Code == api.CodeNotFound && it.op.Kind == api.OpPut && f.byID[it.id] == n:
			// The entry is out of reach for good, so this becomes a new file.
			delete(f.byID, n.ID)
			n.ID, n.Lost, n.Base = "", false, 0
			f.placeShadows()
			f.mark(n, now)
		}
		f.unlock()
	case api.CodeExists:
		f.order.Unlock()
		err := f.catchUp(ctx)
		f.order.Lock()
		if err != nil {
			return err
		}
		if it.op.Kind == api.OpPut && it.op.OnConflict == api.Refuse && it.id == "" {
			if _, v, ok := f.logTarget(&it); ok && v.src != "" {
				// A concurrent creation. The next plan can combine both logs.
				return nil
			}
		}
		f.mu.Lock()
		if n.Lost && it.op.Kind == api.OpPut && f.byID[it.id] == n {
			// Its place was taken after it was deleted elsewhere.
			delete(f.byID, n.ID)
			n.ID, n.Lost, n.Base = "", false, 0
			f.placeShadows()
			f.mark(n, now)
		} else if p := f.nodes[n.Parent]; n.shown() && p != nil && (it.op.Kind == api.OpMkdir || it.op.Kind == api.OpMove || it.op.Kind == api.OpPut) && !it.temp && (n.ID == "" || !f.placed(n)) {
			name := f.freeName(p, n.Name)
			f.event(fsys.Event{Parent: p.Ino, Name: n.Name})
			f.unhook(n, now)
			f.attach(n, p, name, now)
			n.moved = now
			f.event(fsys.Event{Parent: p.Ino, Name: name})
			f.placeShadows()
			f.mark(n, now)
			f.opt.Log("renamed to %s, because the name was taken", f.path(n))
		}
		f.unlock()
	case api.CodeInvalid:
		if it.op.Kind == api.OpMove {
			f.mu.Lock()
			f.putBack(n, now)
			f.unlock()
			break
		}
		f.blame(n, err, 5*time.Minute)
	case api.CodeForbidden, api.CodeFull:
		if len(items) > 1 {
			// The answer is for all of them. One by one, most may go through.
			f.mu.Lock()
			n.failures = 0
			f.alone = now.Add(time.Minute)
			f.mu.Unlock()
			return nil
		}
		f.blame(n, err, time.Duration(min(tries, 10))*time.Minute)
	default:
		f.blame(n, err, 5*time.Minute)
	}
	if tries > 5 {
		f.blame(n, err, time.Minute)
	}
	return f.journal.flush(false)
}

// putBack gives up a move that the server cannot make.
func (f *FS) putBack(n *node, now time.Time) {
	if n.ID == "" || !n.shown() || f.placed(n) {
		return
	}
	if f.settleRemote(n, now) {
		f.mark(n, now)
	}
}

// blame notes why a change cannot be sent, and leaves it for later.
func (f *FS) blame(n *node, err error, wait time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n.problem, n.retry = words(err), time.Now().Add(wait)
	f.opt.Log("cannot send %s: %s", f.path(n), n.problem)
	f.stir()
}

func words(err error) string {
	var refusal *api.Error
	if errors.As(err, &refusal) {
		return refusal.Message
	}
	return err.Error()
}

// Held is a delete that waits for a person to approve it.
type Held struct {
	ID    string    `json:"id"`
	Files int       `json:"files"`
	Paths []string  `json:"paths"`
	At    time.Time `json:"at"`

	back bool            // some of it still has to show up again
	ids  map[string]bool // the files, each one counted once
}

// ownTime is how long a file counts as made just now.
const ownTime = time.Hour

// own says whether this computer made what n deletes just now, and nobody else
// changed it. A lock or a journal must not come back while its delete waits:
// the next program would believe it, and SQLite would undo a transaction.
func (f *FS) own(n *node, now time.Time) bool {
	fresh := func(n *node) bool { return now.Sub(stamp(n.Mine)) < ownTime }
	if n.Folder {
		for _, c := range f.dirty {
			if f.within(c, n) && !fresh(c) {
				return false
			}
		}
	}
	return fresh(n)
}

// heldAs is what is known of a held delete.
func (f *FS) heldAs(id string, now time.Time) *Held {
	i := slices.IndexFunc(f.held, func(h Held) bool { return h.ID == id })
	if i < 0 {
		i = len(f.held)
		f.held = append(f.held, Held{ID: id, At: now, ids: map[string]bool{}})
	}
	return &f.held[i]
}

const (
	saidNo          = "refused" // in place of the hold that a person refused
	saidNoWords     = "A person refused this change. It is only on this computer. To ask again, save it again."
	keptAfterDelete = "deleted-after-save"
	deletedWords    = "This file was deleted after your save reached the drive. Your copy is only on this computer. To put it back, save it again."
)

func localDecision(hold string) bool {
	return hold == saidNo || hold == keptAfterDelete
}

func (n *node) deletedMessage() string {
	if n.Folder {
		return "This folder was deleted while its move was waiting. To put it back, rename it or save something in it."
	}
	return deletedWords
}

// Ask about a refused folder again when a new save depends on it. An
// existing file can still be edited at the folder's old name on the drive.
func (f *FS) askAgain(n *node, now time.Time) {
	if u := f.flight; u != nil && u.Tree != nil && f.releasePath(n) {
		f.saveFlight()
	}
	alone := f.placed(n) || n.ID == "" && n.Name != "" && passing(n.Name)
	for dir := f.nodes[n.Parent]; dir != nil && dir != f.root; dir = f.nodes[dir.Parent] {
		if localDecision(dir.Hold) && (dir.ID == "" || !alone) {
			f.mark(dir, now)
		}
	}
}

// keepRuled notes that a save waits for a person because of a rule. The content
// stays here as it was saved.
func (f *FS) keepRuled(ctx context.Context, req api.CommitRequest, items []item, refusal *api.Error, now time.Time) {
	// RequestHash also accepts an answer lookup after a lost reply. Keep
	// just the receipt, never the original file contents.
	hash, err := req.RequestHash()
	f.mu.Lock()
	var takeBack *api.CommitRequest
	if err == nil {
		takeBack = withdrawal(req.Key, hash[:], f.info.Epoch, refusal.Hold, len(items))
	}
	var move *heldSave
	if it := items[0]; len(items) == 1 && it.op.Kind == api.OpMove && takeBack != nil {
		move = &heldSave{Drive: f.info.ID, Epoch: f.info.Epoch, Key: req.Key, Hash: hash[:],
			Hold: refusal.Hold, Path: it.op.To, MoveBase: it.op.Base, Sent: now.UnixNano()}
		if it.temp {
			move.Path = f.path(it.n)
		}
	}
	if len(items) > 1 {
		f.alone = now.Add(time.Minute) // most of them wait for nobody
	} else if it := items[0]; move != nil && (it.n.ID != it.op.ID || !it.n.shown() || f.path(it.n) != move.Path) {
		f.withdrawLater(move) // moved again while the answer was on its way
		takeBack = nil
	} else if n := items[0].n; f.nodes[n.Ino] == n && !n.Gone && f.isDirty(n) {
		// A late answer must not put a removed or replaced file back in the journal.
		takeBack, n.ruled = n.ruled, takeBack
		if takeBack != nil && takeBack.WithdrawIf.Hold == refusal.Hold {
			takeBack = nil
		}
		// Moves depend on the destination, not the content generation.
		if move != nil || n.gen == items[0].gen {
			n.Move = move
			n.Hold, n.problem = refusal.Hold, words(refusal)
		}
		f.save(n)
		f.opt.Log("%s waits for approval: %s", f.path(n), refusal.Hold)
	} else {
		takeBack = nil
	}
	f.stir()
	f.mu.Unlock()
	if takeBack != nil {
		// A shared request or an older drive may leave the batch pending.
		// Never fall back to a decision on behalf of everyone.
		f.drive.Commit(ctx, *takeBack)
	}
}

// keepHeld notes that a delete waits. The files show up again once the program
// that deletes them is done, or it would never come to an end. Those made here
// only do if a person refuses.
func (f *FS) keepHeld(items []item, refusal *api.Error, now time.Time) {
	f.mu.Lock()
	defer f.unlock()
	if !slices.ContainsFunc(f.held, func(h Held) bool { return h.ID == refusal.Hold }) {
		f.opt.Log("a delete waits for approval: %s", refusal.Hold)
	}
	h := f.heldAs(refusal.Hold, now)
	for _, it := range items {
		it.n.Hold, it.n.Back = h.ID, !f.own(it.n, now)
		h.add(f, it.n, now)
	}
	// What was in a folder waits by itself: others may move it out, or bring the
	// folder back.
	for _, n := range f.dirty {
		if n.Gone && n.Hold == "" {
			for up := f.byID[n.RParent]; up != nil && up.Gone; up = f.byID[up.RParent] {
				if up.Hold == h.ID {
					n.Hold, n.Back = h.ID, up.Back
					h.add(f, n, now)
					break
				}
			}
		}
	}
	f.countHeld()
	f.stir()
}

// add takes in a delete that is part of this one.
func (h *Held) add(f *FS, n *node, now time.Time) {
	f.save(n)
	if n.Back {
		h.back = true
	} else {
		f.vacate(n, now, true)
	}
	if len(h.Paths) < 5 {
		h.Paths = append(h.Paths, f.label(n))
	}
}

func (f *FS) countHeld() {
	for i := range f.held {
		h := &f.held[i]
		for _, n := range f.dirty {
			if !n.Folder && f.heldBy(n) == h.ID {
				h.ids[n.ID] = true
			}
		}
		h.Files = len(h.ids)
	}
}

// showHeld brings back the files of held deletes. If a person approves such a
// delete they go away as a change made elsewhere.
func (f *FS) showHeld(now time.Time) {
	if now.Sub(f.deleted) < quietHeld {
		return
	}
	for i := range f.held {
		f.held[i].back = false
	}
	for _, n := range f.dirty {
		if n.Back {
			f.unbury(n, now)
		}
	}
	f.placeShadows()
	f.stir()
}

func (f *FS) unbury(t *node, now time.Time) {
	if !t.Gone || t.ID == "" {
		return
	}
	t.Gone, t.Each = false, false
	if !t.Folder {
		t.show(now)
	}
	f.shadows[t.Ino] = t
	f.mark(t, now)
	if t.Folder {
		for _, n := range f.dirty {
			if n.Gone && n.RParent == t.ID {
				f.unbury(n, now)
			}
		}
	}
}

// checkHeld ends the wait for saves and deletes that someone decided about.
func (f *FS) checkHeld(ctx context.Context) {
	f.mu.Lock()
	settled := map[string]bool{}
	for _, h := range f.held {
		settled[h.ID] = true
	}
	for _, n := range f.dirty {
		if !n.Gone && n.Hold != "" && !localDecision(n.Hold) {
			settled[n.Hold] = true
		}
	}
	f.mu.Unlock()
	if len(settled) == 0 {
		return
	}
	waiting, err := f.drive.Holds(ctx)
	if err != nil {
		return
	}
	for _, w := range waiting {
		delete(settled, w.ID)
	}
	// What was approved is gone, and must not show up for a moment.
	if len(settled) > 0 && f.catchUp(ctx) != nil {
		return
	}
	approved := f.checkSaves(ctx, settled)
	now := time.Now()
	f.mu.Lock()
	defer f.unlock()
	for _, n := range f.dirty {
		if m := n.Move; m != nil && !n.Lost && n.ID != "" && m.MoveBase != n.RRev &&
			slices.ContainsFunc(waiting, func(w api.Hold) bool { return w.ID == m.Hold }) {
			// The drive can no longer apply the old move after an edit.
			f.withdrawMove(n)
			f.mark(n, now)
		}
	}
	f.held = slices.DeleteFunc(f.held, func(h Held) bool { return settled[h.ID] && !h.back })
	for i := range f.held {
		for _, w := range waiting {
			if w.ID == f.held[i].ID {
				f.held[i].At = w.Created
			}
		}
		delete(settled, f.held[i].ID)
	}
	if len(settled) == 0 {
		return
	}
	for _, n := range f.nodes {
		if settled[n.Again] {
			n.Again = ""
			f.save(n)
		}
	}
	for _, n := range f.dirty {
		if n.Each && settled[n.Hold] {
			n.Hold = "" // it goes once it is empty, or comes back with what is in it
			f.mark(n, now)
		}
	}
	for _, n := range f.dirty {
		allowed, answered := approved[n.Hold]
		move := n.Move != nil && n.Move.Hold == n.Hold
		refused := n.Folder && n.ID == "" || n.Sent != "" && n.Sent != n.RCID && !allowed
		if move {
			refused = answered && !allowed
		}
		switch {
		case !settled[n.Hold]:
		case n.Gone:
			f.unbury(n, now)
		case n.Lost && allowed, move && (n.Lost || n.ID == "") && !refused:
			n.Hold, n.problem, n.ruled, n.Edit, n.Move = keptAfterDelete, n.deletedMessage(), nil, nil, nil
			f.save(n)
		case refused:
			n.Create, n.Edit, n.Move = nil, nil, nil
			n.Hold, n.problem, n.ruled = saidNo, saidNoWords, nil
			f.save(n)
		default:
			n.problem, n.ruled, n.Move = "", nil, nil
			f.mark(n, now)
		}
	}
	f.placeShadows()
	f.stir()
}

// heldSave is the receipt for the edit or move waiting for a person.
func (f *FS) heldSave(n *node) *heldSave {
	h := n.Move
	if h == nil {
		h = n.Edit
	}
	if h != nil && !n.Gone && n.Hold != "" && h.Hold == n.Hold && h.Drive == f.info.ID && h.Epoch == f.info.Epoch {
		return h
	}
	return nil
}

// checkSaves looks up the owner's decisions. An edit may have merged and
// an approved move may be stale. Neither can be inferred from the contents.
// Record false only for a refusal. Recheck transient failures later.
func (f *FS) checkSaves(ctx context.Context, settled map[string]bool) (approved map[string]bool) {
	f.mu.Lock()
	saves := make(map[*heldSave]*node)
	for _, n := range f.dirty {
		if h := f.heldSave(n); h != nil && settled[h.Hold] {
			saves[h] = n
		}
	}
	f.mu.Unlock()
	approved = map[string]bool{}
	for h, n := range saves {
		result, err := f.drive.Commit(ctx, api.CommitRequest{Key: h.Key, AnswerFor: h.Hash})
		switch {
		case err == nil:
			approved[h.Hold] = true
			if len(result.Results) == 1 {
				f.finishHeldCopy(ctx, n, h, result.Results[0])
			}
		case api.CodeOf(err) == api.CodeForbidden:
			// Lost write access also says forbidden.
			info, infoErr := f.drive.Info(ctx)
			if infoErr != nil || !info.Write || info.ID != h.Drive || info.Epoch != h.Epoch {
				delete(settled, h.Hold)
			} else {
				approved[h.Hold] = false
			}
		case transient(err), api.CodeOf(err) == api.CodeHeld, api.CodeOf(err) == api.CodeInternal, ctx.Err() != nil:
			delete(settled, h.Hold)
		}
	}
	return approved
}

// An approved edit of a deleted entry can land beside the file that took
// its name. The feed has already delivered the copy under its own ID.
// Only reconcile it if the writer still has exactly the approved content.
func (f *FS) finishHeldCopy(ctx context.Context, n *node, h *heldSave, res api.OpResult) {
	c := res.Copy
	if res.Outcome != api.Copied || c == nil || c.CopyOf != res.Entry.ID {
		return
	}
	n.io.RLock()
	defer n.io.RUnlock()
	f.mu.Lock()
	if !n.Lost || !n.Dirty || n.Edit != h || f.heldSave(n) != h ||
		n.Sent != c.CID || n.size() != c.Size || n.exec() != c.Exec || len(n.Torn) != 0 {
		f.mu.Unlock()
		return
	}
	it := item{n: n, id: n.ID, gen: n.gen, cid: c.CID}
	v, release, err := f.hold(n)
	f.mu.Unlock()
	if err != nil {
		return
	}
	defer release()
	if !f.matchesCopy(ctx, v, c.CID) {
		return
	}

	f.mu.Lock()
	defer f.unlock()
	peer, live := f.byID[res.Entry.ID], f.byID[c.ID]
	if f.byID[it.id] != n || n.gen != it.gen || !n.Lost || !f.placed(n) || len(n.Torn) != 0 || n.Edit != h || f.heldSave(n) != h ||
		peer == nil || f.shadows[peer.Ino] != peer || peer.RParent != n.RParent || fold(peer.RName) != fold(n.Name) ||
		live == nil || !f.placed(live) || live.Lost || live.Gone || live.RRev != c.Rev || live.RCID != c.CID || live.CopyOf != peer.ID {
		return
	}
	now := time.Now()
	// The feed's copy already has its own writer. Leave it in place,
	// including any edits made before this answer. The old handle keeps
	// its bytes and a later write revives it under a free name.
	if live.Dirty || len(live.Torn) != 0 || live.writers != 0 && n.writers != 0 {
		n.Lost, n.Dirty, n.Hold, n.problem = false, false, "", ""
		n.Edit, n.ruled, n.prep, n.sentFile = nil, nil, nil, sentFile{}
		f.gone(ctx, n, now)
		n.detached = true
		f.placeShadows()
		f.stir()
		return
	}
	if live.writers == 0 {
		f.gone(ctx, live, now)
	}
	n.ruled = nil
	f.split(ctx, it, res.Entry, *c, now)
	if n.ID == c.ID {
		n.read = c.Rev // the new name has exactly what the writer already saw
	}
	f.stir()
}

// Sent describes the request. A later save can have the same size and
// timestamp. Check local bytes under n.io, reusing untouched block hashes.
func (f *FS) matchesCopy(ctx context.Context, v view, cid string) bool {
	if v.data == nil {
		return v.cid == cid
	}
	under, err := f.below(ctx, v.data)
	if err != nil {
		return false
	}
	buf := make([]byte, min(v.size, api.BlockSize))
	hashes := make([]string, len(v.data.blocks))
	for i := range v.data.blocks {
		b := &v.data.blocks[i]
		if !b.here && b.parts == nil {
			if i >= len(under) {
				return false
			}
			hashes[i] = under[i]
			continue
		}
		got, err := f.readView(ctx, v, buf, int64(i)*api.BlockSize)
		if err != nil || int64(got) != api.BlockLen(v.size, int64(i)) {
			return false
		}
		hashes[i] = api.HashBlock(buf[:got])
	}
	return api.ContentID(v.size, hashes) == cid
}
