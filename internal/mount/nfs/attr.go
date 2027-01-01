package nfs

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"hash"
	"syscall"
	"time"

	"github.com/bonito-labs/drive/internal/mount/fsys"
)

const (
	errPerm        = 1
	errNoEnt       = 2
	errIO          = 5
	errAcces       = 13
	errExist       = 17
	errNotDir      = 20
	errInval       = 22
	errFBig        = 27
	errROFS        = 30
	errNameTooLong = 63
	errBadHandle   = 10001
	errNotSync     = 10002
	errNotSupp     = 10004
	errTooSmall    = 10005
	errServerFault = 10006
	errBadType     = 10007
	errJukebox     = 10008

	// macOS shows errNotSupp to programs as an I/O error, and passes its own
	// ENOTSUP on as it is.
	darwinNotSup = 45
)

var errnos = []struct {
	errno  syscall.Errno
	status uint32
}{
	{syscall.EPERM, errPerm}, {syscall.ENOENT, errNoEnt}, {syscall.EIO, errIO}, {syscall.ENXIO, 6},
	{syscall.EACCES, errAcces}, {syscall.EEXIST, errExist}, {syscall.EXDEV, 18}, {syscall.ENODEV, 19},
	{syscall.ENOTDIR, errNotDir}, {syscall.EISDIR, 21}, {syscall.EINVAL, errInval}, {syscall.EFBIG, errFBig},
	{syscall.ENOSPC, 28}, {syscall.EROFS, errROFS}, {syscall.EMLINK, 31}, {syscall.ENAMETOOLONG, errNameTooLong},
	{syscall.ENOTEMPTY, 66}, {syscall.EDQUOT, 69}, {syscall.ESTALE, 70}, {syscall.EBADF, errBadHandle},
	{syscall.ENOTSUP, errNotSupp}, {syscall.EOPNOTSUPP, errNotSupp}, {syscall.ENOSYS, errNotSupp},
	{syscall.EAGAIN, errJukebox}, {syscall.EINTR, errJukebox}, {syscall.ETIMEDOUT, errJukebox},
}

func statusOf(err error) uint32 {
	if err == nil {
		return 0
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return errJukebox
	}
	var n syscall.Errno
	if errors.As(err, &n) {
		for _, m := range errnos {
			if m.errno == n {
				return m.status
			}
		}
	}
	return errIO
}

// How many "no attributes" words follow the status of a failed call.
var failWords = [22]int{2: 2, 3: 1, 4: 1, 5: 1, 6: 1, 7: 2, 8: 2, 9: 2, 10: 2, 11: 2, 12: 2, 13: 2,
	14: 4, 15: 3, 16: 1, 17: 1, 18: 1, 19: 1, 20: 1, 21: 2}

func fail(e *enc, proc, status uint32) {
	e.u32(status)
	for range failWords[proc] {
		e.u32(0)
	}
}

const handleLen = 24

type macer = hash.Hash

func newMAC(key []byte) macer { return hmac.New(sha256.New, key) }

func (s *Server) sign(ino, out []byte) []byte {
	m := s.macs.Get().(macer)
	m.Reset()
	m.Write(ino)
	out = m.Sum(out)
	s.macs.Put(m)
	return out
}

// handle writes a file handle: the inode number and a MAC over it.
func (s *Server) handle(e *enc, ino fsys.Ino) {
	e.u32(handleLen)
	at := len(*e)
	e.u64(uint64(ino))
	var sum [sha256.Size]byte
	*e = append(*e, s.sign((*e)[at:at+8], sum[:0])[:handleLen-8]...)
}

func (s *Server) open(h []byte) (fsys.Ino, bool) {
	if len(h) != handleLen {
		return 0, false
	}
	var sum [sha256.Size]byte
	if !hmac.Equal(h[8:], s.sign(h[:8], sum[:0])[:handleLen-8]) {
		return 0, false
	}
	return fsys.Ino(binary.BigEndian.Uint64(h)), true
}

func nfsTime(e *enc, t time.Time) {
	const maxSec = 1<<32 - 1
	sec, nsec := t.Unix(), t.Nanosecond()
	if sec < 0 {
		sec, nsec = 0, 0
	} else if sec > maxSec {
		sec, nsec = maxSec, 999999999
	}
	e.u32(uint32(sec))
	e.u32(uint32(nsec))
}

func (s *Server) fattr(e *enc, a fsys.Attr) {
	kind := uint32(1)
	switch a.Type {
	case fsys.Folder:
		kind = 2
	case fsys.Symlink:
		kind = 5
	}
	e.u32(kind)
	e.u32(a.Mode & 0o7777)
	e.u32(max(a.Nlink, 1))
	e.u32(s.opt.UID)
	e.u32(s.opt.GID)
	e.u64(uint64(max(a.Size, 0)))
	e.u64(uint64(max(a.Used, 0)))
	e.u64(0)
	e.u64(s.fsid)
	e.u64(uint64(a.Ino))
	nfsTime(e, a.ModTime)
	nfsTime(e, a.ModTime)
	nfsTime(e, a.Changed)
}

// postAttr writes post_op_attr for an attribute the caller already has.
func (s *Server) postAttr(e *enc, a fsys.Attr, err error) {
	e.flag(err == nil)
	if err == nil {
		s.fattr(e, a)
	}
}
