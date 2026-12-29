package vfs

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/bonito-labs/drive/internal/mount/fsys"
)

// room keeps the disk of this computer from filling up to the last byte, where
// even the journal has no place.
type room struct {
	stat func(context.Context) (fsys.Stat, error)
	mu   sync.Mutex
	left int64 // when it was measured at, less what was written since
	at   time.Time
	full bool
}

// spare is how much of a disk stays free.
func spare(total uint64) int64 { return int64(min(total/20, 64<<20)) }

// need fails with ENOSPC when there is no place for size more bytes.
func (f *FS) need(size int64) error {
	r := &f.room
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.left -= size; r.left < 0 || time.Since(r.at) > 250*time.Millisecond {
		st, err := f.room.stat(f.ctx)
		if err != nil {
			return nil // the write itself will tell
		}
		r.left, r.at = int64(st.Free)-spare(st.Total)-size, time.Now()
	}
	if r.full = r.left < 0; r.full {
		return syscall.ENOSPC
	}
	return nil
}

// full says whether the disk has no more place, by a new look if the last one
// said so.
func (f *FS) full() bool {
	f.room.mu.Lock()
	full := f.room.full
	f.room.at = time.Time{}
	f.room.mu.Unlock()
	return full && f.need(0) != nil
}

// makeRoom returns how much the cache may hold: less than it was told when the
// disk gets full.
func (f *FS) makeRoom(used int64) int64 {
	st, err := f.room.stat(f.ctx)
	if err != nil {
		return f.opt.Cache
	}
	limit := max(0, min(f.opt.Cache, used+int64(st.Free)-8*spare(st.Total)))
	f.cache.SetLimit(limit)
	return limit
}

const (
	tornWords = "Not all of this file could be written to the disk of this computer, so it was not sent. Make room if the disk is full, then save the file again."
	// tornTime is how long the writes of one save may take to come in after one of
	// them failed.
	tornTime = 10 * time.Second
)

// tear notes that a write of a program is lost. Many programs do not look at
// what close says, and the rest of the file must not be taken for all of it.
func (f *FS) tear(n *node, at int64, size int64, err error) {
	var no syscall.Errno
	if !errors.As(err, &no) || slices.Contains([]syscall.Errno{syscall.EAGAIN, syscall.EINTR, syscall.ESTALE, syscall.EROFS, syscall.EISDIR, syscall.EINVAL}, no) {
		return
	}
	f.mu.Lock()
	n.Torn, n.tornAt, n.problem = cover(n.Torn, span{at, at + size}), time.Now(), tornWords
	if no == syscall.EFBIG {
		n.problem = "This file is larger than the drive takes, so it was not sent."
	}
	// A failed append to a synced file leaves no dirty bytes to mark.
	// Record the failure before a restart can let it replace another file.
	synced := !n.Dirty && n.shown() && f.nodes[n.Ino] == n
	if n.Dirty || synced {
		f.save(n)
	}
	if n.Dirty {
		f.brand(n, cutMode)
	}
	f.opt.Log("lost a write of %d bytes to %s: %v", size, f.path(n), err)
	f.mu.Unlock()
	if synced {
		if err := f.journal.flush(false); err != nil {
			f.opt.Log("could not record a failed write: %v", err)
		}
	}
}

// cutMode marks the bytes of a file that is not whole. On a full disk a mode can
// still change when the journal cannot, and the mount may end before it can.
const cutMode = 0o700

func (f *FS) brand(n *node, mode fs.FileMode) {
	if n.data != nil {
		os.Chmod(f.files.path(n.data.name), mode)
	}
}

// kept notes that a write came through.
func (f *FS) kept(n *node, at int64, size int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(n.Torn) == 0 {
		return
	}
	var left []span
	for _, t := range n.Torn {
		left = append(left, gaps([]span{{at, at + size}}, t[0], t[1])...)
	}
	f.torn(n, left)
}

func (f *FS) torn(n *node, left []span) {
	if n.Torn = left; len(left) == 0 {
		n.Torn, n.problem = nil, ""
		f.brand(n, 0o600)
	}
	f.save(n)
	nudge(f.wake)
}

// whole returns how much of size bytes from off is not lost, or EIO if none is.
func (n *node) whole(off, size int64) (int64, error) {
	if !n.Dirty {
		return size, nil
	}
	for _, t := range n.Torn {
		if t[0] <= off && off < t[1] {
			return 0, syscall.EIO
		}
		if off < t[0] && t[0] < off+size {
			return t[0] - off, nil
		}
	}
	return size, nil
}
