package nfs

import (
	"context"
	"errors"
	"math"
	"strings"
	"syscall"
	"time"

	"github.com/bonito-labs/drive/internal/mount/fsys"
)

type nfsCall struct {
	s    *Server
	ctx  context.Context
	c    *conn
	proc uint32
	uid  uint32
	d    *dec
	e    *enc
	tr   *trace
	// Why the handle or name in the arguments cannot be used.
	bad uint32
}

func (n *nfsCall) fh() fsys.Ino {
	h := n.d.opaque(64)
	ino, ok := n.s.open(h)
	if !ok {
		n.reject(errBadHandle)
		return 0
	}
	n.c.trusted.Store(true)
	n.tr.ino = ino
	return ino
}

func (n *nfsCall) reject(status uint32) {
	if n.bad == 0 {
		n.bad = status
	}
}

// name reads a file name. "." and ".." are only allowed where dots is true.
func (n *nfsCall) name(dots bool) string {
	name := n.d.str(4096)
	switch {
	case len(name) > 255:
		n.reject(errNameTooLong)
	case name == "" || strings.ContainsAny(name, "/\x00"):
		n.reject(errInval)
	case !dots && name == ".":
		n.reject(errInval)
	case !dots && name == "..":
		n.reject(errExist)
	}
	n.tr.name = name
	return name
}

// ready reports whether the arguments were good, and answers if they were not.
func (n *nfsCall) ready() bool {
	if n.d.bad {
		return false
	}
	if n.bad != 0 {
		fail(n.e, n.proc, n.bad)
		return false
	}
	return true
}

func (n *nfsCall) getattr(ino fsys.Ino) (fsys.Attr, error) { return n.s.opt.FS.Getattr(n.ctx, ino) }

func (n *nfsCall) post(ino fsys.Ino) {
	a, err := n.getattr(ino)
	n.s.postAttr(n.e, a, err)
}

type preAttr struct {
	a   fsys.Attr
	err error
}

func (n *nfsCall) pre(ino fsys.Ino) preAttr {
	a, err := n.getattr(ino)
	return preAttr{a, err}
}

// wcc writes what the object was before the call and what it is now. A client
// takes the difference for its own doing and keeps the data it has, so what it
// was is left out when someone else changed the content in between.
func (n *nfsCall) wcc(p preAttr, ino fsys.Ino) {
	a, err := n.getattr(ino)
	own := p.err == nil && err == nil && a.Swapped.Equal(p.a.Swapped)
	n.e.flag(own)
	if own {
		n.e.u64(uint64(max(p.a.Size, 0)))
		nfsTime(n.e, p.a.ModTime)
		nfsTime(n.e, p.a.Changed)
	}
	n.s.postAttr(n.e, a, err)
}

type sattr struct {
	set  fsys.SetAttr
	uid  *uint32
	none bool
}

func (n *nfsCall) sattr() (out sattr) {
	d := n.d
	if d.flag() {
		m := d.u32() & 0o7777
		out.set.Mode = &m
	}
	if d.flag() {
		u := d.u32()
		out.uid = &u
	}
	if d.flag() {
		d.u32()
	}
	if d.flag() {
		v := d.u64()
		if v > math.MaxInt64 {
			n.reject(errFBig)
		}
		size := int64(v)
		out.set.Size = &size
	}
	if d.u32() == 2 {
		d.u64()
	}
	switch d.u32() {
	case 1:
		t := time.Now()
		out.set.ModTime = &t
	case 2:
		sec, nsec := d.u32(), d.u32()
		t := time.Unix(int64(sec), int64(nsec))
		out.set.ModTime = &t
	}
	out.none = out.set.Mode == nil && out.set.Size == nil && out.set.ModTime == nil
	return out
}

var writes = [22]bool{2: true, 7: true, 8: true, 9: true, 10: true, 11: true, 12: true, 13: true, 14: true, 15: true}

func (s *Server) nfs(n *nfsCall, allowed bool) {
	switch {
	case !allowed:
		fail(n.e, n.proc, errAcces)
		return
	case s.opt.ReadOnly && writes[n.proc]:
		fail(n.e, n.proc, errROFS)
		return
	}
	handlers[n.proc](n)
}

var handlers = [22]func(*nfsCall){
	1: (*nfsCall).doGetattr, 2: (*nfsCall).doSetattr, 3: (*nfsCall).doLookup, 4: (*nfsCall).doAccess,
	5: (*nfsCall).doReadlink, 6: (*nfsCall).doRead, 7: (*nfsCall).doWrite, 8: (*nfsCall).doCreate,
	9: (*nfsCall).doMkdir, 10: (*nfsCall).doSymlink, 11: (*nfsCall).doMknod, 12: (*nfsCall).doRemove,
	13: (*nfsCall).doRemove, 14: (*nfsCall).doRename, 15: (*nfsCall).doLink, 16: (*nfsCall).doReaddir,
	17: (*nfsCall).doReaddir, 18: (*nfsCall).doFsstat, 19: (*nfsCall).doFsinfo, 20: (*nfsCall).doPathconf,
	21: (*nfsCall).doCommit,
}

func (n *nfsCall) doGetattr() {
	ino := n.fh()
	if !n.ready() {
		return
	}
	a, err := n.getattr(ino)
	n.e.u32(statusOf(err))
	if err == nil {
		n.s.fattr(n.e, a)
	}
}

func (n *nfsCall) doSetattr() {
	ino := n.fh()
	set := n.sattr()
	var guard []byte
	if n.d.flag() {
		guard = n.d.fixed(8)
	}
	if !n.ready() {
		return
	}
	if set.none && guard == nil && (set.uid == nil || *set.uid == n.s.opt.UID) {
		// Nothing changes here, but something may have elsewhere. A new size in this
		// answer would reach a program in the middle of the old content, so the client
		// has to ask, and then it drops that content first.
		n.e.u32(0)
		n.e.flag(false)
		n.e.flag(false)
		return
	}
	before := n.pre(ino)
	status := statusOf(before.err)
	if status == 0 && guard != nil {
		var now enc
		nfsTime(&now, before.a.Changed)
		if string(now) != string(guard) {
			status = errNotSync
		}
	}
	if status == 0 && set.uid != nil && *set.uid != n.s.opt.UID {
		status = errPerm
	}
	if status == 0 {
		if set.set.Size != nil {
			n.tr.io, n.tr.off = true, uint64(*set.set.Size)
		}
		if set.set.Mode != nil {
			n.s.modeMu.Lock()
			defer n.s.modeMu.Unlock()
		}
		_, err := n.s.opt.FS.Setattr(n.ctx, ino, set.set)
		status = statusOf(err)
	}
	n.e.u32(status)
	n.wcc(before, ino)
}

func (n *nfsCall) doLookup() {
	dir := n.fh()
	name := n.name(true)
	if !n.ready() {
		return
	}
	fs := n.s.opt.FS
	var a fsys.Attr
	var err error
	switch name {
	case ".":
		a, err = n.getattr(dir)
	case "..":
		var up fsys.Ino
		if up, err = fs.Parent(n.ctx, dir); err == nil {
			a, err = n.getattr(up)
		}
	default:
		a, err = fs.Lookup(n.ctx, dir, name)
	}
	n.e.u32(statusOf(err))
	if err == nil {
		n.s.handle(n.e, a.Ino)
		n.s.postAttr(n.e, a, nil)
	}
	n.post(dir)
}

func (n *nfsCall) doAccess() {
	ino := n.fh()
	want := n.d.u32()
	if !n.ready() {
		return
	}
	a, err := n.getattr(ino)
	n.e.u32(statusOf(err))
	n.s.postAttr(n.e, a, err)
	if err != nil {
		return
	}
	const read, lookup, modify, extend, remove, execute = 1, 2, 4, 8, 16, 32
	bits := a.Mode >> 6
	if n.uid == 0 {
		bits |= 6
		if a.Type == fsys.Folder || a.Mode&0o111 != 0 {
			bits |= 1
		}
	}
	var got uint32
	if bits&4 != 0 {
		got |= read
	}
	if bits&2 != 0 && !n.s.opt.ReadOnly {
		got |= modify | extend
		if a.Type == fsys.Folder {
			got |= remove
		}
	}
	if bits&1 != 0 {
		if a.Type == fsys.Folder {
			got |= lookup
		} else {
			got |= execute
		}
	}
	n.e.u32(got & want)
}

func (n *nfsCall) doReadlink() {
	ino := n.fh()
	if !n.ready() {
		return
	}
	target, err := n.s.opt.FS.Readlink(n.ctx, ino)
	n.e.u32(statusOf(err))
	n.post(ino)
	if err == nil {
		n.e.str(target)
	}
}

// Bytes of a READ reply before the data: status, attributes, count, eof, length.
const readHead = 4 + 4 + 84 + 4 + 4 + 4

func (n *nfsCall) doRead() {
	ino := n.fh()
	off := n.d.u64()
	count := min(n.d.u32(), maxIO)
	n.tr.io, n.tr.off, n.tr.count = true, off, count
	if off > math.MaxInt64-maxIO {
		n.reject(errInval)
	}
	if !n.ready() {
		return
	}
	at := len(*n.e)
	data := at + readHead
	need := data + int(count) + 4
	if cap(*n.e) < need {
		*n.e = append(make(enc, 0, need), *n.e...)
	}
	p := (*n.e)[data : data+int(count)]
	got, eof := 0, false
	for got < len(p) && !eof {
		m, end, err := n.s.opt.FS.Read(n.ctx, ino, p[got:], int64(off)+int64(got))
		if err != nil {
			n.e.u32(statusOf(err))
			n.post(ino)
			return
		}
		got, eof = got+m, end
		if m == 0 {
			break
		}
	}
	a, err := n.s.opt.FS.ReadAttr(n.ctx, ino)
	// The size can change even after a partial read. Its last byte must
	// still be before EOF. An empty read may have started past EOF.
	end := int64(off) + int64(got)
	if eof && (a.Size > end || got > 0 && a.Size < end) || !eof && got > 0 && a.Size <= end {
		err = syscall.EAGAIN
	}
	n.e.u32(0)
	n.s.postAttr(n.e, a, err)
	n.e.u32(uint32(got))
	n.e.flag(eof)
	n.e.u32(uint32(got))
	// Without attributes the head is shorter than planned; append then moves
	// the data down over the gap.
	*n.e = append(*n.e, p[:got]...)
	n.e.pad(got)
}

const unstable, fileSync = 0, 2

func (n *nfsCall) doWrite() {
	ino := n.fh()
	off := n.d.u64()
	count := n.d.u32()
	stable := n.d.u32()
	data := n.d.opaque(maxIO)
	n.tr.io, n.tr.off, n.tr.count, n.tr.stable = true, off, count, int(stable)+1
	if off > math.MaxInt64-maxIO {
		n.reject(errFBig)
	}
	if uint64(count) > uint64(len(data)) || stable > fileSync {
		n.reject(errInval)
	}
	if !n.ready() {
		return
	}
	data = data[:count]
	before := n.pre(ino)
	err := n.s.opt.FS.Write(n.ctx, ino, data, int64(off))
	if errors.Is(err, syscall.EACCES) {
		err = n.writeAsOwner(ino, data, int64(off))
	}
	if err == nil && stable != unstable {
		err = n.s.opt.FS.Sync(n.ctx, ino)
	}
	n.e.u32(statusOf(err))
	n.wcc(before, ino)
	if err != nil {
		return
	}
	n.e.u32(count)
	if stable == unstable {
		n.e.u32(unstable)
	} else {
		n.e.u32(fileSync)
	}
	n.e.u64(n.s.verf)
}

// writeAsOwner writes to a file whose mode forbids it. The client checks the
// mode when a file is opened, and an open file stays writable after that: git
// creates its objects with mode 0444 and then writes them.
func (n *nfsCall) writeAsOwner(ino fsys.Ino, data []byte, off int64) (err error) {
	fs := n.s.opt.FS
	n.s.modeMu.Lock()
	defer n.s.modeMu.Unlock()
	a, err := fs.Getattr(n.ctx, ino)
	if err != nil {
		return err
	}
	if a.Mode&0o200 == 0 {
		open := a.Mode | 0o200
		if _, err := fs.Setattr(n.ctx, ino, fsys.SetAttr{Mode: &open}); err != nil {
			return err
		}
		defer func() {
			_, restore := fs.Setattr(n.ctx, ino, fsys.SetAttr{Mode: &a.Mode})
			err = errors.Join(err, restore)
		}()
	}
	return fs.Write(n.ctx, ino, data, off)
}

// made answers CREATE, MKDIR and SYMLINK.
func (n *nfsCall) made(a fsys.Attr, err error, before preAttr, dir fsys.Ino) {
	n.e.u32(statusOf(err))
	if err == nil {
		n.tr.ino = a.Ino
		n.e.flag(true)
		n.s.handle(n.e, a.Ino)
		n.s.postAttr(n.e, a, nil)
	}
	n.wcc(before, dir)
}

func mode(set sattr, def uint32) uint32 {
	if set.set.Mode != nil {
		return *set.set.Mode
	}
	return def
}

// settle applies what the create call itself could not set.
func (n *nfsCall) settle(a fsys.Attr, set fsys.SetAttr) (fsys.Attr, error) {
	if set.Mode != nil && a.Mode == *set.Mode {
		set.Mode = nil
	}
	if set.Size != nil && a.Size == *set.Size {
		set.Size = nil
	}
	if set.Mode == nil && set.Size == nil && set.ModTime == nil {
		return a, nil
	}
	return n.s.opt.FS.Setattr(n.ctx, a.Ino, set)
}

const guarded, exclusive = 1, 2

func (n *nfsCall) doCreate() {
	dir := n.fh()
	name := n.name(false)
	how := n.d.u32()
	var set sattr
	var verf uint64
	if how == exclusive {
		verf = n.d.u64()
	} else {
		set = n.sattr()
	}
	if how > exclusive {
		n.reject(errInval)
	}
	if !n.ready() {
		return
	}
	fs := n.s.opt.FS
	before := n.pre(dir)
	a, err := fs.Create(n.ctx, dir, name, mode(set, 0o644), how != 0)
	switch {
	case how == exclusive:
		a, err = n.s.exclusive(n.ctx, exclKey{dir, name}, verf, a, err)
	case err == nil && how == guarded:
		a, err = n.settle(a, set.set)
	case err == nil:
		// The file may have been there already: only the size is applied.
		a, err = n.settle(a, fsys.SetAttr{Size: set.set.Size})
	}
	n.made(a, err, before, dir)
}

// exclusive remembers who made a file, so that a repeated request succeeds.
func (s *Server) exclusive(ctx context.Context, key exclKey, verf uint64, a fsys.Attr, err error) (fsys.Attr, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if err == nil {
		for k, v := range s.excl {
			if now.Sub(v.at) > verifierFor {
				delete(s.excl, k)
			}
		}
		s.excl[key] = exclVal{verf, a.Ino, now}
		return a, nil
	}
	old, ok := s.excl[key]
	if statusOf(err) != errExist || !ok || old.verf != verf {
		return a, err
	}
	s.mu.Unlock()
	found, lerr := s.opt.FS.Lookup(ctx, key.dir, key.name)
	s.mu.Lock()
	if lerr != nil || found.Ino != old.ino {
		return a, err
	}
	return found, nil
}

func (n *nfsCall) doMkdir() {
	dir := n.fh()
	name := n.name(false)
	set := n.sattr()
	if !n.ready() {
		return
	}
	before := n.pre(dir)
	a, err := n.s.opt.FS.Mkdir(n.ctx, dir, name, mode(set, 0o755))
	n.made(a, err, before, dir)
}

func (n *nfsCall) doSymlink() {
	dir := n.fh()
	name := n.name(false)
	n.sattr()
	target := n.d.str(4096)
	if !n.ready() {
		return
	}
	before := n.pre(dir)
	a, err := n.s.opt.FS.Symlink(n.ctx, dir, name, target)
	n.made(a, err, before, dir)
}

func (n *nfsCall) doMknod() {
	n.fh()
	n.name(false)
	kind := n.d.u32()
	if !n.ready() {
		return
	}
	status := uint32(errBadType)
	if kind == 3 || kind == 4 || kind == 6 || kind == 7 {
		status = errNotSupp
	}
	fail(n.e, n.proc, status)
}

// doRemove is REMOVE and RMDIR.
func (n *nfsCall) doRemove() {
	dir := n.fh()
	name := n.name(false)
	if !n.ready() {
		return
	}
	before := n.pre(dir)
	remove := n.s.opt.FS.Remove
	if n.proc == 13 {
		remove = n.s.opt.FS.Rmdir
	}
	err := remove(n.ctx, dir, name)
	n.e.u32(statusOf(err))
	n.wcc(before, dir)
}

func (n *nfsCall) doRename() {
	from := n.fh()
	name := n.name(false)
	to := n.fh()
	toName := n.name(false)
	if !n.ready() {
		return
	}
	n.tr.ino, n.tr.name = from, name+" -> "+toName
	b1, b2 := n.pre(from), n.pre(to)
	err := n.s.opt.FS.Rename(n.ctx, from, name, to, toName, false)
	n.e.u32(statusOf(err))
	n.wcc(b1, from)
	n.wcc(b2, to)
}

func (n *nfsCall) doLink() {
	ino := n.fh()
	dir := n.fh()
	name := n.name(false)
	if !n.ready() {
		return
	}
	before := n.pre(dir)
	_, err := n.s.opt.FS.Link(n.ctx, ino, dir, name)
	status := statusOf(err)
	if status == errNotSupp {
		status = darwinNotSup
	}
	n.e.u32(status)
	n.post(ino)
	n.wcc(before, dir)
}

func (n *nfsCall) doReaddir() {
	plus := n.proc == 17
	dir := n.fh()
	cookie := n.d.u64()
	n.d.u64()
	dircount := uint32(maxIO)
	if plus {
		dircount = n.d.u32()
	}
	maxcount := int(min(n.d.u32(), maxIO))
	if !n.ready() {
		return
	}
	n.tr.io, n.tr.off, n.tr.count = true, cookie, uint32(maxcount)

	e := n.e
	start := len(*e)
	self, err := n.getattr(dir)
	if err == nil && self.Type != fsys.Folder {
		e.u32(errNotDir)
		n.s.postAttr(e, self, nil)
		return
	}
	if err != nil {
		e.u32(statusOf(err))
		e.u32(0)
		return
	}
	e.u32(0)
	n.s.postAttr(e, self, nil)
	e.u64(0)

	count, names := 0, 0
	add := func(a fsys.Attr, name string, cookie uint64) bool {
		mark := len(*e)
		e.u32(1)
		e.u64(uint64(a.Ino))
		e.str(name)
		e.u64(cookie)
		names += len(*e) - mark - 4
		if plus {
			n.s.postAttr(e, a, nil)
			e.u32(1)
			n.s.handle(e, a.Ino)
		}
		if len(*e)-start+8 > maxcount || count > 0 && uint32(names) > dircount {
			*e = (*e)[:mark]
			return false
		}
		count++
		return true
	}

	full := false
	after := cookie
	if cookie < 2 {
		if cookie == 0 {
			full = !add(self, ".", 1)
		}
		if !full {
			up := self
			if parent, err := n.s.opt.FS.Parent(n.ctx, dir); err == nil && parent != dir {
				if a, err := n.getattr(parent); err == nil {
					up = a
				}
			}
			full = !add(up, "..", 2)
		}
	}
	if after <= 2 {
		after = 0
	}
	eof := false
	for !full && !eof {
		limit := min(max((maxcount-(len(*e)-start))/64, 1), 1024)
		list, end, err := n.s.opt.FS.Readdir(n.ctx, dir, after, limit)
		if err != nil {
			*e = (*e)[:start]
			e.u32(statusOf(err))
			n.s.postAttr(e, self, nil)
			return
		}
		for _, x := range list {
			if !add(x.Attr, x.Name, x.Cookie) {
				full = true
				break
			}
			after = x.Cookie
		}
		eof = end && !full
		if len(list) == 0 {
			eof = !full
			break
		}
	}
	if count == 0 && full {
		*e = (*e)[:start]
		e.u32(errTooSmall)
		n.s.postAttr(e, self, nil)
		return
	}
	e.u32(0)
	e.flag(eof)
}

func (n *nfsCall) doFsstat() {
	ino := n.fh()
	if !n.ready() {
		return
	}
	st, err := n.s.opt.FS.Statfs(n.ctx)
	n.e.u32(statusOf(err))
	n.post(ino)
	if err != nil {
		return
	}
	const spare = 1 << 30
	for _, v := range []uint64{st.Total, st.Free, st.Free, st.Files + spare, spare, spare} {
		n.e.u64(v)
	}
	n.e.u32(0)
}

func (n *nfsCall) doFsinfo() {
	ino := n.fh()
	if !n.ready() {
		return
	}
	n.e.u32(0)
	n.post(ino)
	for _, v := range []uint32{maxIO, maxIO, 4096, maxIO, maxIO, 4096, 64 << 10} {
		n.e.u32(v)
	}
	n.e.u64(math.MaxInt64)
	n.e.u32(0)
	n.e.u32(1)
	n.e.u32(0x1 | 0x2 | 0x8 | 0x10) // link, symlink, homogeneous, cansettime
}

func (n *nfsCall) doPathconf() {
	ino := n.fh()
	if !n.ready() {
		return
	}
	n.e.u32(0)
	n.post(ino)
	n.e.u32(32000) // linkmax
	n.e.u32(255)   // name_max
	n.e.flag(true) // no_trunc
	n.e.flag(true) // chown_restricted
	n.e.flag(true) // case_insensitive
	n.e.flag(true) // case_preserving
}

func (n *nfsCall) doCommit() {
	ino := n.fh()
	off := n.d.u64()
	count := n.d.u32()
	n.tr.io, n.tr.off, n.tr.count = true, off, count
	if !n.ready() {
		return
	}
	before := n.pre(ino)
	var err error
	if !n.s.opt.ReadOnly {
		err = n.s.opt.FS.Sync(n.ctx, ino)
	}
	n.e.u32(statusOf(err))
	n.wcc(before, ino)
	if err == nil {
		n.e.u64(n.s.verf)
	}
}
