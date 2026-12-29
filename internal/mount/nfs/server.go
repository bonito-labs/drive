package nfs

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/maphash"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/bonito-labs/drive/internal/mount/fsys"
)

// Options says what to serve and to whom.
type Options struct {
	FS       fsys.FS
	UID, GID uint32
	ReadOnly bool
	Name     string // volume name shown in Finder and mount(8)
	Browse   bool   // show the volume in Finder's sidebar and on the desktop
	Log      func(format string, args ...any)
	Trace    bool // also log every call
}

const (
	maxIO       = 1 << 20
	maxRecord   = maxIO + 64<<10
	smallBuf    = 4 << 10
	perConn     = 64
	maxConns    = 16
	maxSlow     = 256
	drcSize     = 2048
	parkedFor   = 90 * time.Second
	verifierFor = 10 * time.Minute
)

// Server is one running NFS server. It can be mounted once.
type Server struct {
	opt    Options
	ln     net.Listener
	export string
	fsid   uint64
	verf   uint64
	ctx    context.Context
	cancel context.CancelFunc
	macs   sync.Pool
	seed   maphash.Seed
	// How long a call may take before it is answered "try later".
	slowAfter time.Duration
	slow      atomic.Int32
	wg        sync.WaitGroup

	// Held while a mode is changed, so that writeAsOwner cannot undo a chmod.
	modeMu sync.Mutex

	mu       sync.Mutex
	conns    []*conn
	closed   bool
	mnted    bool
	drc      map[callKey]*call
	drcOrder []callKey
	parked   map[callKey]*call
	excl     map[exclKey]exclVal
}

type conn struct {
	nc      net.Conn
	wmu     sync.Mutex
	slots   chan struct{}
	trusted atomic.Bool // has shown a file handle that we made
}

type callKey struct {
	xid, proc uint32
	sum       uint64
}

// call is a request that another copy of the same request may wait for.
type call struct {
	done  chan struct{}
	reply []byte
	at    time.Time
}

type exclKey struct {
	dir  fsys.Ino
	name string
}

type exclVal struct {
	verf uint64
	ino  fsys.Ino
	at   time.Time
}

var (
	smallPool = sync.Pool{New: func() any { b := make([]byte, 0, smallBuf); return &b }}
	bigPool   = sync.Pool{New: func() any { b := make([]byte, 0, maxRecord); return &b }}
)

func getBuf(n int) *[]byte {
	p := &smallPool
	if n > smallBuf {
		p = &bigPool
	}
	b := p.Get().(*[]byte)
	*b = (*b)[:0]
	return b
}

func putBuf(b *[]byte) {
	switch c := cap(*b); {
	case c == smallBuf:
		smallPool.Put(b)
	case c >= maxRecord && c <= 2*maxRecord:
		bigPool.Put(b)
	}
}

// volume is a name for the mount table. mount_nfs of macOS 27 refuses one with
// anything but ASCII; the folder it is mounted on may have any name.
func volume(name string) string {
	name = strings.Map(func(r rune) rune {
		switch {
		case r < ' ' || r == '/' || r == ':':
			return '-'
		case r >= utf8.RuneSelf:
			return -1
		}
		return r
	}, norm.NFD.String(name))
	if name = strings.TrimSpace(name); strings.Trim(name, "-. ") == "" || len(name) > 200 {
		return "Bonito"
	}
	return name
}

// Serve listens on a random port of 127.0.0.1.
func Serve(opt Options) (*Server, error) {
	if opt.FS == nil {
		return nil, errors.New("nfs: no file system")
	}
	var secret [64]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	name := volume(opt.Name)
	s := &Server{
		opt:       opt,
		ln:        ln,
		export:    "/" + hex.EncodeToString(secret[:16]) + "/" + name,
		fsid:      binary.BigEndian.Uint64(secret[16:]),
		verf:      binary.BigEndian.Uint64(secret[24:]),
		seed:      maphash.MakeSeed(),
		slowAfter: 5 * time.Second,
		drc:       map[callKey]*call{},
		parked:    map[callKey]*call{},
		excl:      map[exclKey]exclVal{},
	}
	key := append([]byte(nil), secret[32:]...)
	s.macs.New = func() any { return newMAC(key) }
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.wg.Add(1)
	go s.accept()
	return s, nil
}

// Port is the TCP port for both MOUNT and NFS.
func (s *Server) Port() int { return s.ln.Addr().(*net.TCPAddr).Port }

// Close stops the server. Unmount first: a mount without its server is dead.
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	conns := append([]*conn(nil), s.conns...)
	s.mu.Unlock()
	s.cancel()
	err := s.ln.Close()
	for _, c := range conns {
		c.nc.Close()
	}
	s.wg.Wait()
	return err
}

func (s *Server) logf(format string, args ...any) {
	if s.opt.Log != nil {
		s.opt.Log(format, args...)
	}
}

func (s *Server) accept() {
	defer s.wg.Done()
	for {
		nc, err := s.ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			s.logf("nfs: accept: %v", err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		c := &conn{nc: nc, slots: make(chan struct{}, perConn)}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			nc.Close()
			return
		}
		// Strangers must not be able to keep the kernel from reconnecting.
		if len(s.conns) >= maxConns {
			drop := s.conns[0]
			for _, o := range s.conns {
				if !o.trusted.Load() {
					drop = o
					break
				}
			}
			drop.nc.Close()
		}
		s.conns = append(s.conns, c)
		s.wg.Add(1)
		s.mu.Unlock()
		go s.serveConn(c)
	}
}

func (s *Server) serveConn(c *conn) {
	defer s.wg.Done()
	defer func() {
		c.nc.Close()
		s.mu.Lock()
		for i, o := range s.conns {
			if o == c {
				s.conns = append(s.conns[:i], s.conns[i+1:]...)
				break
			}
		}
		s.mu.Unlock()
	}()
	r := bufio.NewReaderSize(c.nc, 64<<10)
	for {
		buf, err := readRecord(r)
		if err != nil {
			if err != io.EOF && !errors.Is(err, net.ErrClosed) {
				s.logf("nfs: read: %v", err)
			}
			return
		}
		select {
		case c.slots <- struct{}{}:
		case <-s.ctx.Done():
			return
		}
		go s.serveRecord(c, buf)
	}
}

var errTooLong = errors.New("nfs: record too long")

// readRecord joins the fragments of one RPC record.
func readRecord(r io.Reader) (*[]byte, error) {
	var buf *[]byte
	var hdr [4]byte
	for frags := 0; ; frags++ {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return nil, err
		}
		mark := binary.BigEndian.Uint32(hdr[:])
		n, have := int(mark&^(1<<31)), 0
		if buf != nil {
			have = len(*buf)
		}
		if n > maxRecord-have || frags > 1024 {
			return nil, errTooLong
		}
		if buf == nil {
			buf = getBuf(n)
		} else if have+n > cap(*buf) {
			big := getBuf(maxRecord)
			*big = append(*big, *buf...)
			putBuf(buf)
			buf = big
		}
		*buf = (*buf)[:have+n]
		if _, err := io.ReadFull(r, (*buf)[have:]); err != nil {
			return nil, err
		}
		if mark&(1<<31) != 0 {
			return buf, nil
		}
	}
}

func (s *Server) send(c *conn, reply []byte, xid uint32) {
	binary.BigEndian.PutUint32(reply, 1<<31|uint32(len(reply)-4))
	binary.BigEndian.PutUint32(reply[4:], xid)
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.nc.SetWriteDeadline(time.Now().Add(30 * time.Second))
	if _, err := c.nc.Write(reply); err != nil {
		c.nc.Close()
	}
}

const (
	progNFS   = 100003
	progMount = 100005

	acceptOK     = 0
	progUnavail  = 1
	progMismatch = 2
	procUnavail  = 3
	garbageArgs  = 4
)

// header starts a reply: room for the record mark and xid, then "accepted".
func header(e *enc, stat uint32) {
	e.u32(0)
	e.u32(0)
	e.u32(1)
	e.u32(0)
	e.u32(0)
	e.u32(0)
	e.u32(stat)
}

type request struct {
	xid, prog, vers, proc uint32
	uid                   uint32
	sys                   bool // AUTH_SYS
	args                  []byte
}

// parse returns false for something that is not an RPC version 2 call.
func parse(p []byte) (r request, rpcvers uint32, ok bool) {
	d := dec{b: p}
	r.xid = d.u32()
	if d.u32() != 0 {
		return r, 0, false
	}
	rpcvers = d.u32()
	r.prog, r.vers, r.proc = d.u32(), d.u32(), d.u32()
	flavor, cred := d.u32(), d.opaque(400)
	d.u32()
	d.opaque(400)
	if d.bad {
		return r, rpcvers, false
	}
	if flavor == 1 {
		a := dec{b: cred}
		a.u32()
		a.opaque(255)
		r.uid = a.u32()
		r.sys = !a.bad
	}
	r.args = d.b
	return r, rpcvers, true
}

func (s *Server) sum(r *request) uint64 {
	var h maphash.Hash
	h.SetSeed(s.seed)
	var p [12]byte
	binary.BigEndian.PutUint32(p[:], r.prog)
	binary.BigEndian.PutUint32(p[4:], r.proc)
	binary.BigEndian.PutUint32(p[8:], r.uid)
	h.Write(p[:])
	h.Write(r.args)
	return h.Sum64()
}

// Calls that give a different answer when run again.
var runOnce = [22]bool{2: true, 8: true, 9: true, 10: true, 11: true, 12: true, 13: true, 14: true, 15: true}

func (s *Server) serveRecord(c *conn, in *[]byte) {
	r, rpcvers, ok := parse(*in)
	if !ok {
		c.nc.Close()
		putBuf(in)
		<-c.slots
		return
	}
	var bad enc
	switch {
	case rpcvers != 2:
		bad = enc{0, 0, 0, 0, 0, 0, 0, 0}
		for _, v := range []uint32{1, 1, 0, 2, 2} {
			bad.u32(v)
		}
	case r.prog != progNFS && r.prog != progMount:
		header(&bad, progUnavail)
	case r.vers != 3:
		header(&bad, progMismatch)
		bad.u32(3)
		bad.u32(3)
	case r.prog == progNFS && r.proc > 21, r.prog == progMount && r.proc > 5:
		header(&bad, procUnavail)
	}
	if bad != nil {
		s.send(c, bad, r.xid)
		putBuf(in)
		<-c.slots
		return
	}
	s.dispatch(c, in, r)
}

// jukebox is the reply that makes the client ask again later.
func jukebox(r request) []byte {
	var e enc
	header(&e, acceptOK)
	if r.prog == progNFS && r.proc > 0 {
		fail(&e, r.proc, errJukebox)
	}
	return e
}

// dispatch runs one call. A slow one is answered "try later" and goes on; the
// client asks again with a new xid, so it is found by its arguments.
func (s *Server) dispatch(c *conn, in *[]byte, r request) {
	once := r.prog == progNFS && runOnce[r.proc]
	cl := &call{done: make(chan struct{})}
	var key callKey
	var old *call

	s.mu.Lock()
	// A change makes the parked answer of an earlier read stale.
	if r.prog == progNFS && writes[r.proc] {
		for k := range s.parked {
			if !writes[k.proc] {
				delete(s.parked, k)
			}
		}
	}
	if once || len(s.parked) > 0 {
		key = callKey{r.xid, r.proc, s.sum(&r)}
		pk := callKey{0, r.proc, key.sum}
		if once {
			old = s.drc[key]
		}
		if p := s.parked[pk]; old == nil && p != nil {
			select {
			case <-p.done:
				delete(s.parked, pk)
				if time.Since(p.at) < parkedFor {
					old = p
				}
			default:
				old = p
			}
		}
	}
	// Too many calls are stuck: start no more, but keep answering.
	if old == nil && s.slow.Load() >= maxSlow {
		s.mu.Unlock()
		s.send(c, jukebox(r), r.xid)
		putBuf(in)
		<-c.slots
		return
	}
	if once && s.drc[key] == nil {
		if old != nil {
			s.drc[key] = old
		} else {
			s.drc[key] = cl
		}
		s.drcOrder = append(s.drcOrder, key)
		if len(s.drcOrder) > drcSize {
			delete(s.drc, s.drcOrder[0])
			s.drcOrder = s.drcOrder[1:]
		}
	}
	s.mu.Unlock()

	if old != nil {
		t := time.NewTimer(s.slowAfter)
		defer t.Stop()
		if s.opt.Trace {
			s.logf("rpc %s %-11s xid=%08x again", time.Now().Format("15:04:05.000000"), procName(r.prog, r.proc), r.xid)
		}
		select {
		case <-old.done:
			s.mu.Lock()
			if pk := (callKey{0, r.proc, key.sum}); s.parked[pk] == old {
				delete(s.parked, pk)
			}
			s.mu.Unlock()
			s.send(c, append([]byte(nil), old.reply...), r.xid)
		case <-t.C:
			s.send(c, jukebox(r), r.xid)
		}
		putBuf(in)
		<-c.slots
		return
	}

	var mu sync.Mutex
	finished, gaveUp := false, false
	t := time.AfterFunc(s.slowAfter, func() {
		mu.Lock()
		if finished {
			mu.Unlock()
			return
		}
		gaveUp = true
		s.mu.Lock()
		now := time.Now()
		for k, p := range s.parked {
			if !p.at.IsZero() && now.Sub(p.at) > parkedFor {
				delete(s.parked, k)
			}
		}
		s.parked[callKey{0, r.proc, s.sum(&r)}] = cl
		s.mu.Unlock()
		reply := jukebox(r)
		s.slow.Add(1)
		<-c.slots
		mu.Unlock()
		s.send(c, reply, r.xid)
	})

	size := smallBuf
	if r.prog == progNFS && (r.proc == 6 || r.proc == 16 || r.proc == 17) {
		size = maxRecord
	}
	out := getBuf(size)
	status := s.run(c, &r, (*enc)(out))
	t.Stop()

	mu.Lock()
	finished = true
	late := gaveUp
	if once {
		cl.reply = append([]byte(nil), *out...)
		if status == errJukebox {
			s.mu.Lock()
			if s.drc[key] == cl {
				delete(s.drc, key)
			}
			s.mu.Unlock()
		}
	} else if late {
		cl.reply = append([]byte(nil), *out...)
	}
	s.mu.Lock()
	cl.at = time.Now()
	s.mu.Unlock()
	close(cl.done)
	mu.Unlock()

	if !late {
		s.send(c, *out, r.xid)
		<-c.slots
	} else {
		s.slow.Add(-1)
	}
	putBuf(out)
	putBuf(in)
}

// run writes the whole reply and returns the NFS status in it.
func (s *Server) run(c *conn, r *request, e *enc) (status uint32) {
	start := time.Now()
	var tr trace
	defer func() {
		if p := recover(); p != nil {
			s.logf("nfs: panic in call %d/%d: %v", r.prog, r.proc, p)
			*e = (*e)[:0]
			header(e, acceptOK)
			if r.prog == progNFS && r.proc > 0 {
				fail(e, r.proc, errServerFault)
			}
			status = errServerFault
		}
		if s.opt.Trace {
			name := procName(r.prog, r.proc)
			s.logf("rpc %s %-11s xid=%08x %s-> %d %s", start.Format("15:04:05.000000"), name, r.xid, &tr, status, time.Since(start).Round(time.Microsecond))
		}
	}()
	header(e, acceptOK)
	if r.proc == 0 {
		return 0
	}
	allowed := r.sys && (r.uid == s.opt.UID || r.uid == 0)
	d := &dec{b: r.args}
	if r.prog == progMount {
		s.mount(r.proc, allowed, d, e)
	} else {
		s.nfs(&nfsCall{s: s, ctx: s.ctx, c: c, proc: r.proc, uid: r.uid, d: d, e: e, tr: &tr}, allowed)
	}
	if d.bad {
		*e = (*e)[:0]
		header(e, garbageArgs)
		return 0
	}
	if len(*e) >= 32 && r.prog == progNFS {
		status = binary.BigEndian.Uint32((*e)[28:])
	}
	return status
}

const (
	mntOK       = 0
	mntErrNoEnt = 2
	mntErrAcces = 13
)

func (s *Server) mount(proc uint32, allowed bool, d *dec, e *enc) {
	switch proc {
	case 1:
		path := d.str(1024)
		if d.bad {
			return
		}
		if !allowed {
			e.u32(mntErrAcces)
			return
		}
		s.mu.Lock()
		ok := path == s.export && !s.mnted
		if ok {
			s.mnted = true
		}
		s.mu.Unlock()
		switch {
		case ok:
			e.u32(mntOK)
			s.handle(e, fsys.Root)
			e.u32(1)
			e.u32(1)
		case path == s.export:
			e.u32(mntErrAcces)
		default:
			e.u32(mntErrNoEnt)
		}
	case 2, 5: // DUMP and EXPORT list nothing: the export path is a secret.
		e.u32(0)
	}
}

type trace struct {
	ino    fsys.Ino
	name   string
	off    uint64
	count  uint32
	stable int
	io     bool
}

func (t *trace) String() string {
	out := ""
	if t.ino != 0 {
		out = fmt.Sprintf("ino=%d ", t.ino)
	}
	if t.name != "" {
		out += fmt.Sprintf("name=%q ", t.name)
	}
	if t.io {
		out += fmt.Sprintf("off=%d count=%d ", t.off, t.count)
	}
	if t.stable > 0 {
		out += fmt.Sprintf("stable=%d ", t.stable-1)
	}
	return out
}

func procName(prog, proc uint32) string {
	if prog == progMount {
		return fmt.Sprintf("MOUNT/%d", proc)
	}
	return [22]string{"NULL", "GETATTR", "SETATTR", "LOOKUP", "ACCESS", "READLINK", "READ", "WRITE", "CREATE", "MKDIR", "SYMLINK",
		"MKNOD", "REMOVE", "RMDIR", "RENAME", "LINK", "READDIR", "READDIRPLUS", "FSSTAT", "FSINFO", "PATHCONF", "COMMIT"}[proc]
}
