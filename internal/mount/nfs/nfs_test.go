package nfs

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/mount/fsys"
)

type memNode struct {
	attr    fsys.Attr
	parent  fsys.Ino
	data    []byte
	target  string
	entries map[string]*memEnt
}

type memEnt struct {
	ino    fsys.Ino
	cookie uint64
}

type memFS struct {
	mu      sync.Mutex
	nodes   map[fsys.Ino]*memNode
	ino     fsys.Ino
	cookie  uint64
	syncs   atomic.Int32
	removes atomic.Int32
	// Set before a test starts using them.
	readDelay, removeDelay time.Duration
	readErr                error
	enforceMode            bool
}

func newMem() *memFS {
	m := &memFS{nodes: map[fsys.Ino]*memNode{}, ino: fsys.Root, cookie: fsys.FirstCookie}
	m.nodes[fsys.Root] = &memNode{attr: fsys.Attr{Ino: fsys.Root, Type: fsys.Folder, Mode: 0o755}, parent: fsys.Root, entries: map[string]*memEnt{}}
	return m
}

func (m *memFS) touch(n *memNode) {
	n.attr.ModTime = time.Now()
	n.attr.Changed = n.attr.ModTime
	n.attr.Size = int64(len(n.data))
}

func (m *memFS) get(ino fsys.Ino) (*memNode, error) {
	if n := m.nodes[ino]; n != nil {
		return n, nil
	}
	return nil, syscall.ESTALE
}

func (m *memFS) dir(ino fsys.Ino) (*memNode, error) {
	n, err := m.get(ino)
	if err == nil && n.entries == nil {
		err = syscall.ENOTDIR
	}
	return n, err
}

func (m *memFS) ReadAttr(ctx context.Context, ino fsys.Ino) (fsys.Attr, error) {
	return m.Getattr(ctx, ino)
}

func (m *memFS) Getattr(_ context.Context, ino fsys.Ino) (fsys.Attr, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, err := m.get(ino)
	if err != nil {
		return fsys.Attr{}, err
	}
	return n.attr, nil
}

func (m *memFS) Setattr(_ context.Context, ino fsys.Ino, set fsys.SetAttr) (fsys.Attr, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, err := m.get(ino)
	if err != nil {
		return fsys.Attr{}, err
	}
	if set.Size != nil {
		if *set.Size > 1<<24 {
			return fsys.Attr{}, syscall.EFBIG
		}
		n.data = append(n.data, make([]byte, max(0, int(*set.Size)-len(n.data)))...)[:*set.Size]
	}
	m.touch(n)
	if set.Mode != nil {
		n.attr.Mode = *set.Mode
	}
	if set.ModTime != nil {
		n.attr.ModTime = *set.ModTime
	}
	return n.attr, nil
}

func (m *memFS) Lookup(_ context.Context, dir fsys.Ino, name string) (fsys.Attr, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, err := m.dir(dir)
	if err != nil {
		return fsys.Attr{}, err
	}
	e := d.entries[name]
	if e == nil {
		return fsys.Attr{}, syscall.ENOENT
	}
	return m.nodes[e.ino].attr, nil
}

func (m *memFS) Parent(_ context.Context, ino fsys.Ino) (fsys.Ino, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, err := m.get(ino)
	if err != nil {
		return 0, err
	}
	return n.parent, nil
}

func (m *memFS) Readdir(_ context.Context, dir fsys.Ino, after uint64, limit int) ([]fsys.DirEntry, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, err := m.dir(dir)
	if err != nil {
		return nil, false, err
	}
	var out []fsys.DirEntry
	for name, e := range d.entries {
		if e.cookie > after {
			out = append(out, fsys.DirEntry{Name: name, Cookie: e.cookie, Attr: m.nodes[e.ino].attr})
		}
	}
	slices.SortFunc(out, func(a, b fsys.DirEntry) int { return int(a.Cookie) - int(b.Cookie) })
	end := len(out) <= limit
	return out[:min(limit, len(out))], end, nil
}

func (m *memFS) add(dir fsys.Ino, name string, typ fsys.Type, mode uint32) (*memNode, error) {
	d, err := m.dir(dir)
	if err != nil {
		return nil, err
	}
	if d.entries[name] != nil {
		return nil, syscall.EEXIST
	}
	m.ino++
	m.cookie++
	n := &memNode{attr: fsys.Attr{Ino: m.ino, Type: typ, Mode: mode, Nlink: 1}, parent: dir}
	if typ == fsys.Folder {
		n.entries = map[string]*memEnt{}
	}
	m.nodes[m.ino] = n
	d.entries[name] = &memEnt{m.ino, m.cookie}
	m.touch(n)
	m.touch(d)
	return n, nil
}

func (m *memFS) Create(ctx context.Context, dir fsys.Ino, name string, mode uint32, exclusive bool) (fsys.Attr, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, err := m.add(dir, name, fsys.File, mode)
	if err == syscall.EEXIST && !exclusive {
		return m.nodes[m.nodes[dir].entries[name].ino].attr, nil
	}
	if err != nil {
		return fsys.Attr{}, err
	}
	return n.attr, nil
}

func (m *memFS) Mkdir(_ context.Context, dir fsys.Ino, name string, mode uint32) (fsys.Attr, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, err := m.add(dir, name, fsys.Folder, mode)
	if err != nil {
		return fsys.Attr{}, err
	}
	return n.attr, nil
}

func (m *memFS) Symlink(_ context.Context, dir fsys.Ino, name, target string) (fsys.Attr, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, err := m.add(dir, name, fsys.Symlink, 0o777)
	if err != nil {
		return fsys.Attr{}, err
	}
	n.target = target
	return n.attr, nil
}

func (m *memFS) Readlink(_ context.Context, ino fsys.Ino) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, err := m.get(ino)
	if err != nil {
		return "", err
	}
	if n.attr.Type != fsys.Symlink {
		return "", syscall.EINVAL
	}
	return n.target, nil
}

func (m *memFS) Link(_ context.Context, ino, dir fsys.Ino, name string) (fsys.Attr, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, err := m.get(ino)
	if err != nil {
		return fsys.Attr{}, err
	}
	d, err := m.dir(dir)
	if err != nil {
		return fsys.Attr{}, err
	}
	if d.entries[name] != nil {
		return fsys.Attr{}, syscall.EEXIST
	}
	m.cookie++
	d.entries[name] = &memEnt{ino, m.cookie}
	n.attr.Nlink++
	return n.attr, nil
}

func (m *memFS) unlink(dir fsys.Ino, name string, folder bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, err := m.dir(dir)
	if err != nil {
		return err
	}
	e := d.entries[name]
	if e == nil {
		return syscall.ENOENT
	}
	n := m.nodes[e.ino]
	switch {
	case folder && n.entries == nil:
		return syscall.ENOTDIR
	case !folder && n.entries != nil:
		return syscall.EISDIR
	case len(n.entries) > 0:
		return syscall.ENOTEMPTY
	}
	delete(d.entries, name)
	m.touch(d)
	return nil
}

func (m *memFS) Remove(_ context.Context, dir fsys.Ino, name string) error {
	m.removes.Add(1)
	time.Sleep(m.removeDelay)
	return m.unlink(dir, name, false)
}

func (m *memFS) Rmdir(_ context.Context, dir fsys.Ino, name string) error {
	return m.unlink(dir, name, true)
}

func (m *memFS) Rename(_ context.Context, dir fsys.Ino, name string, toDir fsys.Ino, toName string, _ bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, err := m.dir(dir)
	if err != nil {
		return err
	}
	to, err := m.dir(toDir)
	if err != nil {
		return err
	}
	e := d.entries[name]
	if e == nil {
		return syscall.ENOENT
	}
	delete(d.entries, name)
	to.entries[toName] = e
	m.nodes[e.ino].parent = toDir
	m.touch(d)
	m.touch(to)
	return nil
}

func (m *memFS) Read(_ context.Context, ino fsys.Ino, p []byte, off int64) (int, bool, error) {
	time.Sleep(m.readDelay)
	m.mu.Lock()
	defer m.mu.Unlock()
	n, err := m.get(ino)
	if err != nil || m.readErr != nil {
		return 0, false, cmp.Or(err, m.readErr)
	}
	c := copy(p, n.data[min(off, int64(len(n.data))):])
	return c, off+int64(c) >= int64(len(n.data)), nil
}

func (m *memFS) Write(_ context.Context, ino fsys.Ino, p []byte, off int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, err := m.get(ino)
	if err != nil {
		return err
	}
	if m.enforceMode && n.attr.Mode&0o200 == 0 {
		return syscall.EACCES
	}
	if off+int64(len(p)) > 1<<24 {
		return syscall.EFBIG
	}
	if need := int(off) + len(p); need > len(n.data) {
		n.data = append(n.data, make([]byte, need-len(n.data))...)
	}
	copy(n.data[off:], p)
	m.touch(n)
	return nil
}

func (m *memFS) Sync(context.Context, fsys.Ino) error       { m.syncs.Add(1); return nil }
func (m *memFS) Open(context.Context, fsys.Ino, bool) error { return nil }
func (m *memFS) Release(context.Context, fsys.Ino, bool)    {}
func (m *memFS) Statfs(context.Context) (fsys.Stat, error) {
	return fsys.Stat{Total: 100, Free: 50, Files: 3}, nil
}

const testUID = 501

type client struct {
	t   testing.TB
	nc  net.Conn
	uid uint32
	xid uint32
}

func start(t testing.TB, opt Options) (*Server, *client) {
	opt.UID, opt.GID, opt.Name = testUID, 20, "Test Drive"
	if opt.FS == nil {
		opt.FS = newMem()
	}
	s, err := Serve(opt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, dial(t, s)
}

func dial(t testing.TB, s *Server) *client {
	nc, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", s.Port()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { nc.Close() })
	return &client{t: t, nc: nc, uid: testUID, xid: 100}
}

func rpcCall(xid, prog, vers, proc, uid uint32, args []byte) []byte {
	var e enc
	for _, v := range []uint32{0, xid, 0, 2, prog, vers, proc, 1} {
		e.u32(v)
	}
	var cred enc
	cred.u32(0)
	cred.str("host")
	cred.u32(uid)
	cred.u32(20)
	cred.u32(0)
	e.opaque(cred)
	e.u32(0)
	e.u32(0)
	e = append(e, args...)
	binary.BigEndian.PutUint32(e, 1<<31|uint32(len(e)-4))
	return e
}

func (c *client) write(p []byte) {
	if _, err := c.nc.Write(p); err != nil {
		c.t.Fatal(err)
	}
}

// read returns the xid, the accept status and what follows it.
func (c *client) read() (uint32, uint32, *dec) {
	c.nc.SetReadDeadline(time.Now().Add(10 * time.Second))
	p, err := readRecord(c.nc)
	if err != nil {
		c.t.Fatal(err)
	}
	d := &dec{b: append([]byte(nil), *p...)}
	xid := d.u32()
	d.fixed(16)
	return xid, d.u32(), d
}

func (c *client) raw(prog, proc uint32, args []byte) (uint32, *dec) {
	c.xid++
	c.write(rpcCall(c.xid, prog, 3, proc, c.uid, args))
	xid, accept, d := c.read()
	if xid != c.xid {
		c.t.Fatalf("xid %d, want %d", xid, c.xid)
	}
	return accept, d
}

// nfs returns the status and the rest of the reply.
func (c *client) nfs(proc uint32, args []byte) (uint32, *dec) {
	accept, d := c.raw(progNFS, proc, args)
	if accept != 0 {
		c.t.Fatalf("proc %d: accept status %d", proc, accept)
	}
	return d.u32(), d
}

func (c *client) mnt(path string) (uint32, []byte) {
	var a enc
	a.str(path)
	_, d := c.raw(progMount, 1, a)
	if st := d.u32(); st != 0 {
		return st, nil
	}
	return 0, d.opaque(64)
}

func args(v ...any) []byte {
	var e enc
	for _, x := range v {
		switch x := x.(type) {
		case fsys.Ino:
			panic("use handle")
		case []byte:
			e.opaque(x)
		case string:
			e.str(x)
		case int:
			e.u32(uint32(x))
		case uint64:
			e.u64(x)
		case bool:
			e.flag(x)
		case enc:
			e = append(e, x...)
		}
	}
	return e
}

func fh(s *Server, ino fsys.Ino) []byte {
	var e enc
	s.handle(&e, ino)
	return e[4:]
}

// sattr with an optional mode and size; times are left alone.
func setAttrs(mode, size int) enc {
	var e enc
	e.flag(mode >= 0)
	if mode >= 0 {
		e.u32(uint32(mode))
	}
	e.u32(0)
	e.u32(0)
	e.flag(size >= 0)
	if size >= 0 {
		e.u64(uint64(size))
	}
	e.u32(0)
	e.u32(0)
	return e
}

func skipPost(d *dec) {
	if d.flag() {
		d.fixed(84)
	}
}

func skipWcc(d *dec) {
	if d.flag() {
		d.fixed(24)
	}
	skipPost(d)
}

func want(t testing.TB, got uint32, d *dec, status uint32, what string) {
	t.Helper()
	if got != status || d.bad {
		t.Fatalf("%s: status %d, want %d (bad=%v)", what, got, status, d.bad)
	}
}

// created reads the handle from a CREATE, MKDIR or SYMLINK reply.
func created(t testing.TB, d *dec) []byte {
	if !d.flag() {
		t.Fatal("no handle")
	}
	h := d.opaque(64)
	skipPost(d)
	skipWcc(d)
	if d.bad || len(d.b) != 0 {
		t.Fatal("bad create reply")
	}
	return h
}

func done(t testing.TB, d *dec) {
	t.Helper()
	if d.bad || len(d.b) != 0 {
		t.Fatalf("reply has the wrong shape: bad=%v left=%d", d.bad, len(d.b))
	}
}

func (c *client) create(dir []byte, name string) []byte {
	st, d := c.nfs(8, args(dir, name, 1, setAttrs(0o644, -1)))
	want(c.t, st, d, 0, "create "+name)
	return created(c.t, d)
}

func (c *client) writeAt(h []byte, off int, data []byte, stable int) {
	st, d := c.nfs(7, args(h, uint64(off), len(data), stable, data))
	want(c.t, st, d, 0, "write")
	skipWcc(d)
	n, got := d.u32(), d.u32()
	d.fixed(8)
	if int(n) != len(data) || (stable == 0) != (got == 0) {
		c.t.Fatalf("write: count %d committed %d", n, got)
	}
	done(c.t, d)
}

func (c *client) readAt(h []byte, off, count int) (uint32, []byte, bool) {
	st, d := c.nfs(6, args(h, uint64(off), count))
	skipPost(d)
	if st != 0 {
		done(c.t, d)
		return st, nil, false
	}
	d.u32()
	eof := d.flag()
	data := d.opaque(maxIO)
	done(c.t, d)
	return 0, data, eof
}

func (c *client) readdir(h []byte, cookie uint64, size int, plus bool) (names []string, last uint64, eof bool) {
	var a []byte
	proc := uint32(16)
	if plus {
		proc, a = 17, args(h, cookie, uint64(0), size, size)
	} else {
		a = args(h, cookie, uint64(0), size)
	}
	st, d := c.nfs(proc, a)
	want(c.t, st, d, 0, "readdir")
	if used := len(d.b) + 4; used > size {
		c.t.Fatalf("readdir reply %d bytes, limit %d", used, size)
	}
	skipPost(d)
	d.u64()
	for d.flag() {
		d.u64()
		names = append(names, d.str(255))
		last = d.u64()
		if plus {
			skipPost(d)
			if d.flag() {
				d.opaque(64)
			}
		}
	}
	eof = d.flag()
	done(c.t, d)
	return names, last, eof
}

func TestProcedures(t *testing.T) {
	m := newMem()
	s, c := start(t, Options{FS: m})
	accept, d := c.raw(progNFS, 0, nil)
	if accept != 0 || len(d.b) != 0 {
		t.Fatal("NULL")
	}
	st, root := c.mnt(s.export)
	if st != 0 || !bytes.Equal(root, fh(s, fsys.Root)) {
		t.Fatal("MNT", st)
	}

	st, d = c.nfs(1, args(root))
	want(t, st, d, 0, "getattr")
	d.fixed(84)
	done(t, d)

	f := c.create(root, "a")
	c.writeAt(f, 0, []byte("hello world"), 0)
	if m.syncs.Load() != 0 {
		t.Fatal("unstable write synced")
	}
	c.writeAt(f, 6, []byte("there"), 2)
	if m.syncs.Load() != 1 {
		t.Fatal("stable write not synced")
	}
	st, d = c.nfs(21, args(f, uint64(0), 0))
	want(t, st, d, 0, "commit")
	skipWcc(d)
	d.fixed(8)
	done(t, d)
	if st, data, eof := c.readAt(f, 0, 100); st != 0 || string(data) != "hello there" || !eof {
		t.Fatalf("read %d %q %v", st, data, eof)
	}
	if _, data, eof := c.readAt(f, 1, 3); string(data) != "ell" || eof {
		t.Fatalf("read %q %v", data, eof)
	}

	st, d = c.nfs(2, args(f, setAttrs(0o600, 5), false))
	want(t, st, d, 0, "setattr")
	skipWcc(d)
	done(t, d)
	st, d = c.nfs(2, args(f, setAttrs(0o600, -1), true, 1, 1))
	want(t, st, d, errNotSync, "setattr guard")
	a, _ := m.Getattr(t.Context(), 2)
	var guard enc
	nfsTime(&guard, a.Changed)
	st, d = c.nfs(2, args(f, setAttrs(0o755, -1), true, guard))
	want(t, st, d, 0, "setattr good guard")

	st, d = c.nfs(3, args(root, "a"))
	want(t, st, d, 0, "lookup")
	if !bytes.Equal(d.opaque(64), f) {
		t.Fatal("lookup handle")
	}
	skipPost(d)
	skipPost(d)
	done(t, d)
	st, d = c.nfs(3, args(root, "missing"))
	want(t, st, d, errNoEnt, "lookup missing")
	skipPost(d)
	done(t, d)

	st, d = c.nfs(4, args(f, 63))
	want(t, st, d, 0, "access")
	skipPost(d)
	if got := d.u32(); got != 1|4|8|32 {
		t.Fatalf("access %d", got)
	}
	done(t, d)

	st, d = c.nfs(9, args(root, "dir", setAttrs(0o700, -1)))
	want(t, st, d, 0, "mkdir")
	dir := created(t, d)
	for _, name := range []string{".", ".."} {
		st, d = c.nfs(3, args(dir, name))
		want(t, st, d, 0, "lookup "+name)
		got := d.opaque(64)
		if (name == ".") != bytes.Equal(got, dir) || (name == "..") != bytes.Equal(got, root) {
			t.Fatal("dots")
		}
	}

	st, d = c.nfs(10, args(root, "ln", setAttrs(-1, -1), "a/b"))
	want(t, st, d, 0, "symlink")
	ln := created(t, d)
	st, d = c.nfs(5, args(ln))
	want(t, st, d, 0, "readlink")
	skipPost(d)
	if d.str(100) != "a/b" {
		t.Fatal("readlink")
	}
	done(t, d)

	for kind, status := range map[int]uint32{7: errNotSupp, 4: errNotSupp, 1: errBadType} {
		st, d = c.nfs(11, args(root, "fifo", kind))
		want(t, st, d, status, "mknod")
		skipWcc(d)
		done(t, d)
	}

	st, d = c.nfs(15, args(f, dir, "hard"))
	want(t, st, d, 0, "link")
	skipPost(d)
	skipWcc(d)
	done(t, d)

	st, d = c.nfs(14, args(root, "a", dir, "b"))
	want(t, st, d, 0, "rename")
	skipWcc(d)
	skipWcc(d)
	done(t, d)

	st, d = c.nfs(13, args(root, "dir"))
	want(t, st, d, 66, "rmdir not empty")
	skipWcc(d)
	done(t, d)
	for _, name := range []string{"b", "hard"} {
		st, d = c.nfs(12, args(dir, name))
		want(t, st, d, 0, "remove")
	}
	st, d = c.nfs(13, args(root, "dir"))
	want(t, st, d, 0, "rmdir")

	st, d = c.nfs(18, args(root))
	want(t, st, d, 0, "fsstat")
	skipPost(d)
	d.fixed(52)
	done(t, d)
	st, d = c.nfs(19, args(root))
	want(t, st, d, 0, "fsinfo")
	skipPost(d)
	d.fixed(48)
	done(t, d)
	st, d = c.nfs(20, args(root))
	want(t, st, d, 0, "pathconf")
	skipPost(d)
	d.fixed(24)
	done(t, d)

	if names, _, eof := c.readdir(root, 0, 4096, false); !eof || !slices.Equal(names, []string{".", "..", "ln"}) {
		t.Fatal("readdir", names)
	}
	if names, _, eof := c.readdir(root, 0, 4096, true); !eof || !slices.Equal(names, []string{".", "..", "ln"}) {
		t.Fatal("readdirplus", names)
	}
	st, d = c.nfs(16, args(root, uint64(0), uint64(0), 100))
	want(t, st, d, errTooSmall, "tiny readdir")
	skipPost(d)
	done(t, d)

	for _, bad := range []string{"", "x/y", "x\x00", ".", ".."} {
		st, d = c.nfs(12, args(root, bad))
		if st == 0 {
			t.Fatalf("remove %q succeeded", bad)
		}
		skipWcc(d)
		done(t, d)
	}
	st, d = c.nfs(3, args(root, string(bytes.Repeat([]byte("n"), 256))))
	want(t, st, d, errNameTooLong, "long name")

	// MOUNT's other procedures.
	for _, proc := range []uint32{0, 2, 3, 4, 5} {
		var a enc
		if proc == 3 {
			a.str(s.export)
		}
		accept, d := c.raw(progMount, proc, a)
		if accept != 0 || bytes.Contains(d.b, []byte(s.export[1:20])) {
			t.Fatal("mount proc", proc)
		}
	}
}

func TestCreateModes(t *testing.T) {
	s, c := start(t, Options{})
	root := fh(s, fsys.Root)
	create := func(how int, rest any) (uint32, *dec) { return c.nfs(8, args(root, "f", how, rest)) }
	st, d := create(2, uint64(7))
	want(t, st, d, 0, "exclusive")
	h := created(t, d)
	st, d = create(2, uint64(7))
	want(t, st, d, 0, "exclusive again")
	if !bytes.Equal(h, created(t, d)) {
		t.Fatal("another file")
	}
	st, d = create(2, uint64(8))
	want(t, st, d, errExist, "exclusive other verifier")
	st, d = create(1, setAttrs(-1, -1))
	want(t, st, d, errExist, "guarded")
	c.writeAt(h, 0, []byte("data"), 0)
	st, d = create(0, setAttrs(0o600, -1))
	want(t, st, d, 0, "unchecked")
	if _, data, _ := c.readAt(h, 0, 10); string(data) != "data" {
		t.Fatal("unchecked changed the file")
	}
	st, d = create(0, setAttrs(-1, 0))
	want(t, st, d, 0, "unchecked truncate")
	if _, data, _ := c.readAt(h, 0, 10); len(data) != 0 {
		t.Fatal("not truncated")
	}
}

func TestWriteToReadOnlyModeFile(t *testing.T) {
	m := newMem()
	m.enforceMode = true
	s, c := start(t, Options{FS: m})
	st, d := c.nfs(8, args(fh(s, fsys.Root), "obj", 1, setAttrs(0o444, -1)))
	want(t, st, d, 0, "create")
	h := created(t, d)
	c.writeAt(h, 0, []byte("blob"), 0)
	a, _ := m.Getattr(t.Context(), 2)
	if _, data, _ := c.readAt(h, 0, 10); string(data) != "blob" || a.Mode != 0o444 {
		t.Fatalf("data %q mode %o", data, a.Mode)
	}
}

func TestHandlesUsersAndExport(t *testing.T) {
	s, c := start(t, Options{})
	root := fh(s, fsys.Root)
	for _, bad := range [][]byte{nil, root[:23], append([]byte(nil), make([]byte, 24)...), append(append([]byte(nil), root[:23]...), root[23]^1)} {
		st, d := c.nfs(1, args(bad))
		want(t, st, d, errBadHandle, "bad handle")
		done(t, d)
	}
	other, _ := start(t, Options{})
	st, d := c.nfs(1, args(fh(other, fsys.Root)))
	want(t, st, d, errBadHandle, "handle of another server")
	st, d = c.nfs(1, args(fh(s, 999)))
	want(t, st, d, 70, "stale")

	c.uid = 502
	if st, _ := c.mnt(s.export); st != mntErrAcces {
		t.Fatal("stranger mounted", st)
	}
	for proc := uint32(1); proc <= 21; proc++ {
		st, d := c.nfs(proc, args(root))
		want(t, st, d, errAcces, "wrong uid")
		d.fixed(4 * failWords[proc])
		done(t, d)
	}
	c.uid = 0
	st, d = c.nfs(1, args(root))
	want(t, st, d, 0, "root may")
	c.uid = testUID
	if st, _ := c.mnt("/nope"); st != mntErrNoEnt {
		t.Fatal("wrong path", st)
	}
	if st, _ := c.mnt(s.export); st != 0 {
		t.Fatal("first mount", st)
	}
	if st, _ := c.mnt(s.export); st != mntErrAcces {
		t.Fatal("second mount", st)
	}
}

func TestReadOnly(t *testing.T) {
	s, c := start(t, Options{ReadOnly: true})
	root := fh(s, fsys.Root)
	for proc := uint32(1); proc <= 21; proc++ {
		if !writes[proc] {
			continue
		}
		st, d := c.nfs(proc, args(root))
		want(t, st, d, errROFS, "read only")
		d.fixed(4 * failWords[proc])
		done(t, d)
	}
	st, d := c.nfs(4, args(root, 63))
	want(t, st, d, 0, "access")
	skipPost(d)
	if got := d.u32(); got != 3 {
		t.Fatal("access", got)
	}
}

func TestGarbage(t *testing.T) {
	s, c := start(t, Options{})
	for proc := uint32(1); proc <= 21; proc++ {
		if accept, _ := c.raw(progNFS, proc, []byte{0, 0, 0, 24}); accept != garbageArgs {
			t.Fatal("truncated arguments", proc, accept)
		}
	}
	if accept, _ := c.raw(progNFS, 7, args(fh(s, 1), uint64(0), 1, 0, 1<<30)); accept != garbageArgs {
		t.Fatal("huge opaque", accept)
	}
	if accept, _ := c.raw(progNFS, 22, nil); accept != procUnavail {
		t.Fatal("proc", accept)
	}
	if accept, _ := c.raw(100000, 0, nil); accept != progUnavail {
		t.Fatal("prog", accept)
	}
	for _, p := range [][]byte{
		{0xff, 0xff, 0xff, 0xff},                       // a record of 2 GiB
		{0x80, 0, 0, 8, 1, 2, 3, 4, 5, 6, 7, 8},        // not a call
		{0, 0x10, 0, 0},                                // then nothing
		bytes.Repeat([]byte{0, 0, 0, 0}, 2000),         // endless empty fragments
		{0x80, 0, 0, 40, 1, 2, 3, 4, 0, 0, 0, 0, 0, 0}, // cut short
	} {
		x := dial(t, s)
		x.write(p)
		x.nc.(*net.TCPConn).CloseWrite()
		x.nc.SetReadDeadline(time.Now().Add(5 * time.Second))
		if n, err := x.nc.Read(make([]byte, 1)); n != 0 || err == nil {
			t.Fatal("connection stayed open")
		}
	}
	// A record in two fragments is one call.
	call := rpcCall(7, progNFS, 3, 1, testUID, args(fh(s, 1)))[4:]
	var split enc
	split.u32(10)
	split = append(split, call[:10]...)
	split.u32(1<<31 | uint32(len(call)-10))
	c.write(append(split, call[10:]...))
	if xid, _, d := c.read(); xid != 7 || d.u32() != 0 {
		t.Fatal("fragments")
	}
}

func TestTooManyConnections(t *testing.T) {
	s, c := start(t, Options{})
	root := fh(s, fsys.Root)
	c.nfs(1, args(root))
	for range 2 * maxConns {
		dial(t, s)
	}
	late := dial(t, s)
	st, d := late.nfs(1, args(root))
	want(t, st, d, 0, "new connection")
	st, d = c.nfs(1, args(root))
	want(t, st, d, 0, "trusted connection kept")
}

func TestSameXidRunsOnce(t *testing.T) {
	m := newMem()
	s, c := start(t, Options{FS: m})
	root := fh(s, fsys.Root)
	c.create(root, "f")
	req := rpcCall(9000, progNFS, 3, 12, testUID, args(root, "f"))
	var replies [][]byte
	for range 2 {
		c.write(req)
		_, _, d := c.read()
		replies = append(replies, d.b)
	}
	// Also from a new connection, as after a reconnect.
	other := dial(t, s)
	other.write(req)
	_, _, d := other.read()
	replies = append(replies, d.b)
	if binary.BigEndian.Uint32(replies[0]) != 0 || !bytes.Equal(replies[0], replies[1]) || !bytes.Equal(replies[0], replies[2]) || m.removes.Load() != 1 {
		t.Fatal("removes", m.removes.Load(), replies)
	}
}

func TestSlowCallsAnswerLaterAndRunOnce(t *testing.T) {
	m := newMem()
	s, c := start(t, Options{FS: m})
	s.slowAfter = 50 * time.Millisecond
	root := fh(s, fsys.Root)
	f := c.create(root, "f")
	c.writeAt(f, 0, []byte("slow data"), 0)
	m.readDelay, m.removeDelay = 300*time.Millisecond, 300*time.Millisecond

	for _, x := range []struct {
		proc uint32
		args []byte
	}{{6, args(f, uint64(0), 100)}, {12, args(root, "f")}} {
		st, d := c.nfs(x.proc, x.args)
		want(t, st, d, errJukebox, "slow")
		d.fixed(4 * failWords[x.proc])
		done(t, d)
		// Other calls are not held up.
		begin := time.Now()
		st, d = c.nfs(1, args(root))
		want(t, st, d, 0, "getattr meanwhile")
		if time.Since(begin) > 40*time.Millisecond {
			t.Fatal("blocked")
		}
		tries := 0
		for st = errJukebox; st == errJukebox; tries++ {
			st, d = c.nfs(x.proc, x.args)
		}
		want(t, st, d, 0, "retry")
		if x.proc == 6 {
			skipPost(d)
			d.u64()
			if got := d.opaque(100); string(got) != "slow data" {
				t.Fatalf("read %q", got)
			}
		}
	}
	if m.removes.Load() != 1 {
		t.Fatal("removes", m.removes.Load())
	}
}

func TestManySlowReadsDoNotStopOthers(t *testing.T) {
	m := newMem()
	s, c := start(t, Options{FS: m})
	s.slowAfter = 50 * time.Millisecond
	root := fh(s, fsys.Root)
	f := c.create(root, "f")
	m.readDelay = time.Second
	for i := range perConn {
		c.write(rpcCall(uint32(1000+i), progNFS, 3, 6, testUID, args(f, uint64(i), 10)))
	}
	c.write(rpcCall(5, progNFS, 3, 1, testUID, args(root)))
	begin := time.Now()
	for {
		if xid, _, _ := c.read(); xid == 5 {
			break
		}
	}
	if d := time.Since(begin); d > 500*time.Millisecond {
		t.Fatal("waited", d)
	}
}

func TestEAGAIN(t *testing.T) {
	m := newMem()
	s, c := start(t, Options{FS: m})
	f := c.create(fh(s, fsys.Root), "f")
	m.readErr = syscall.EAGAIN
	if st, _, _ := c.readAt(f, 0, 10); st != errJukebox {
		t.Fatal(st)
	}
}

func TestErrnos(t *testing.T) {
	for _, m := range errnos {
		if got := statusOf(fmt.Errorf("wrapped: %w", m.errno)); got != m.status {
			t.Errorf("%v: %d, want %d", m.errno, got, m.status)
		}
	}
	if statusOf(nil) != 0 || statusOf(io.ErrUnexpectedEOF) != errIO || statusOf(context.DeadlineExceeded) != errJukebox {
		t.Error("fallbacks")
	}
}

func TestConcurrent(t *testing.T) {
	s, c := start(t, Options{})
	root := fh(s, fsys.Root)
	files := [][]byte{}
	for i := range 4 {
		files = append(files, c.create(root, fmt.Sprint(i)))
	}
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			c := dial(t, s)
			data := bytes.Repeat([]byte{byte(i + 1)}, 100<<10)
			for j := range 100 {
				c.write(rpcCall(uint32(i*1000+j), progNFS, 3, 7, testUID, args(files[i], uint64(j*len(data)), len(data), 0, data)))
			}
			for range 100 {
				if _, _, d := c.read(); d.u32() != 0 {
					t.Error("write failed")
				}
			}
			for j := range 100 {
				if _, got, _ := c.readAt(files[i], j*len(data), len(data)); !bytes.Equal(got, data) {
					t.Error("data differs")
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestReaddirPaging(t *testing.T) {
	for _, plus := range []bool{false, true} {
		s, c := start(t, Options{})
		root := fh(s, fsys.Root)
		var all []string
		for i := range 300 {
			name := fmt.Sprintf("file-%03d", i)
			c.create(root, name)
			all = append(all, name)
		}
		var got []string
		cookie, pages := uint64(0), 0
		for {
			names, last, eof := c.readdir(root, cookie, 2048, plus)
			got = append(got, names...)
			cookie = last
			pages++
			// Delete what was just listed: the rest must still all come.
			for _, n := range names {
				if n[0] != '.' {
					c.nfs(12, args(root, n))
				}
			}
			if eof {
				break
			}
		}
		if pages < 5 || !slices.Equal(got[2:], all) {
			t.Fatal(plus, pages, len(got))
		}
	}
}

func FuzzDecode(f *testing.F) {
	s, err := Serve(Options{FS: newMem(), UID: testUID})
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { s.Close() })
	root := fh(s, fsys.Root)
	for proc := range uint32(22) {
		f.Add(rpcCall(1, progNFS, 3, proc, testUID, args(root, "name", 0, setAttrs(0o644, 3), uint64(5), 100, "more"))[4:])
	}
	f.Add(rpcCall(1, progMount, 3, 1, testUID, args(s.export))[4:])
	f.Fuzz(func(t *testing.T, p []byte) {
		r, vers, ok := parse(p)
		if !ok || vers != 2 || r.prog == progNFS && r.proc > 21 || r.prog != progNFS && r.proc > 5 {
			return
		}
		var out enc
		if s.run(&conn{}, &r, &out) == errServerFault {
			t.Fatal("panic")
		}
		if len(out)%4 != 0 || len(out) > maxRecord {
			t.Fatal("reply length", len(out))
		}
	})
}
