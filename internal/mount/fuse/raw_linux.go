package fuse

import (
	"context"
	"errors"
	"sync"
	"syscall"
	"time"

	"github.com/bonito-labs/drive/internal/mount/fsys"
	gofuse "github.com/hanwen/go-fuse/v2/fuse"
)

// fhWriter is the file handle of a writer. FLUSH carries nothing but the handle.
const fhWriter = 1

// version tells whether pages the kernel kept from an earlier open still hold.
type version struct {
	size           int64
	modified, seen time.Time
}

type rawFS struct {
	gofuse.RawFileSystem
	opt    Options
	fs     fsys.FS
	notify func(fsys.Event)

	closing  chan struct{}
	stopOnce sync.Once

	mu       sync.Mutex
	versions map[fsys.Ino]version
}

func newRawFS(opt Options, notify func(fsys.Event)) *rawFS {
	return &rawFS{
		RawFileSystem: gofuse.NewDefaultRawFileSystem(),
		opt:           opt,
		fs:            opt.FS,
		notify:        notify,
		closing:       make(chan struct{}),
		versions:      map[fsys.Ino]version{},
	}
}

func (r *rawFS) String() string { return "bonito" }

// stop ends the waits for bytes that are still on their way.
func (r *rawFS) stop() { r.stopOnce.Do(func() { close(r.closing) }) }

// do runs one call, repeating it while the FS answers EAGAIN.
func (r *rawFS) do(cancel <-chan struct{}, call func(context.Context) error) gofuse.Status {
	ctx := &gofuse.Context{Cancel: cancel}
	wait := time.Millisecond
	for {
		err := call(ctx)
		if !errors.Is(err, syscall.EAGAIN) {
			return r.status(err)
		}
		select {
		case <-cancel:
			return gofuse.EINTR
		case <-r.closing:
			return gofuse.EIO
		case <-time.After(wait):
		}
		wait = min(2*wait, 50*time.Millisecond)
	}
}

func (r *rawFS) status(err error) gofuse.Status {
	var errno syscall.Errno
	switch {
	case err == nil:
		return gofuse.OK
	case errors.As(err, &errno):
		return gofuse.Status(errno)
	case errors.Is(err, context.Canceled):
		return gofuse.EINTR
	}
	r.opt.Log("fuse: %v", err)
	return gofuse.EIO
}

func typeBits(t fsys.Type) uint32 {
	switch t {
	case fsys.Folder:
		return syscall.S_IFDIR
	case fsys.Symlink:
		return syscall.S_IFLNK
	}
	return syscall.S_IFREG
}

func (r *rawFS) attr(a fsys.Attr, out *gofuse.Attr) {
	out.Ino = uint64(a.Ino)
	out.Mode = typeBits(a.Type) | a.Mode&0o7777
	out.Nlink = a.Nlink
	out.Size = uint64(a.Size)
	out.Blocks = uint64(a.Used+511) / 512
	out.Blksize = 128 << 10
	out.Uid, out.Gid = r.opt.UID, r.opt.GID
	out.SetTimes(&a.ModTime, &a.ModTime, &a.Changed)
}

func (r *rawFS) entry(a fsys.Attr, out *gofuse.EntryOut) {
	out.NodeId = uint64(a.Ino)
	out.SetEntryTimeout(r.opt.AttrTimeout)
	out.SetAttrTimeout(r.opt.AttrTimeout)
	r.attr(a, &out.Attr)
}

// reply runs a call that yields a directory entry.
func (r *rawFS) reply(cancel <-chan struct{}, out *gofuse.EntryOut, call func(context.Context) (fsys.Attr, error)) gofuse.Status {
	return r.do(cancel, func(ctx context.Context) error {
		a, err := call(ctx)
		if err == nil {
			r.entry(a, out)
		}
		return err
	})
}

func (r *rawFS) Lookup(cancel <-chan struct{}, h *gofuse.InHeader, name string, out *gofuse.EntryOut) gofuse.Status {
	st := r.reply(cancel, out, func(ctx context.Context) (fsys.Attr, error) {
		return r.fs.Lookup(ctx, fsys.Ino(h.NodeId), name)
	})
	if st == gofuse.ENOENT {
		// Node id 0 lets the kernel remember that the name is absent.
		out.SetEntryTimeout(r.opt.AttrTimeout)
		return gofuse.OK
	}
	return st
}

func (r *rawFS) Forget(node, _ uint64) { r.forgetVersion(fsys.Ino(node)) }

func (r *rawFS) forgetVersion(ino fsys.Ino) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.versions, ino)
}

func (r *rawFS) GetAttr(cancel <-chan struct{}, in *gofuse.GetAttrIn, out *gofuse.AttrOut) gofuse.Status {
	return r.do(cancel, func(ctx context.Context) error {
		a, err := r.fs.Getattr(ctx, fsys.Ino(in.NodeId))
		if err == nil {
			out.SetTimeout(r.opt.AttrTimeout)
			r.attr(a, &out.Attr)
		}
		return err
	})
}

// SetAttr accepts and drops owner and access time: every file belongs to the
// mounting user, and refusing would make cp -a and tar complain.
func (r *rawFS) SetAttr(cancel <-chan struct{}, in *gofuse.SetAttrIn, out *gofuse.AttrOut) gofuse.Status {
	var set fsys.SetAttr
	if mode, ok := in.GetMode(); ok {
		set.Mode = &mode
	}
	if size, ok := in.GetSize(); ok {
		n := int64(size)
		if n < 0 {
			return gofuse.EINVAL
		}
		set.Size = &n
	}
	if t, ok := in.GetMTime(); ok {
		set.ModTime = &t
	}
	ino := fsys.Ino(in.NodeId)
	return r.do(cancel, func(ctx context.Context) error {
		var a fsys.Attr
		var err error
		if set == (fsys.SetAttr{}) {
			a, err = r.fs.Getattr(ctx, ino)
		} else {
			a, err = r.fs.Setattr(ctx, ino, set)
		}
		if err == nil {
			out.SetTimeout(r.opt.AttrTimeout)
			r.attr(a, &out.Attr)
		}
		return err
	})
}

func (r *rawFS) Mknod(cancel <-chan struct{}, in *gofuse.MknodIn, name string, out *gofuse.EntryOut) gofuse.Status {
	if kind := in.Mode & syscall.S_IFMT; kind != 0 && kind != syscall.S_IFREG {
		return gofuse.Status(syscall.ENOTSUP)
	}
	return r.reply(cancel, out, func(ctx context.Context) (fsys.Attr, error) {
		return r.fs.Create(ctx, fsys.Ino(in.NodeId), name, in.Mode&0o7777, true)
	})
}

func (r *rawFS) Mkdir(cancel <-chan struct{}, in *gofuse.MkdirIn, name string, out *gofuse.EntryOut) gofuse.Status {
	return r.reply(cancel, out, func(ctx context.Context) (fsys.Attr, error) {
		return r.fs.Mkdir(ctx, fsys.Ino(in.NodeId), name, in.Mode&0o7777)
	})
}

func (r *rawFS) Symlink(cancel <-chan struct{}, h *gofuse.InHeader, target, name string, out *gofuse.EntryOut) gofuse.Status {
	return r.reply(cancel, out, func(ctx context.Context) (fsys.Attr, error) {
		return r.fs.Symlink(ctx, fsys.Ino(h.NodeId), name, target)
	})
}

func (r *rawFS) Link(cancel <-chan struct{}, in *gofuse.LinkIn, name string, out *gofuse.EntryOut) gofuse.Status {
	return r.reply(cancel, out, func(ctx context.Context) (fsys.Attr, error) {
		return r.fs.Link(ctx, fsys.Ino(in.Oldnodeid), fsys.Ino(in.NodeId), name)
	})
}

func (r *rawFS) Readlink(cancel <-chan struct{}, h *gofuse.InHeader) (target []byte, st gofuse.Status) {
	st = r.do(cancel, func(ctx context.Context) error {
		s, err := r.fs.Readlink(ctx, fsys.Ino(h.NodeId))
		target = []byte(s)
		return err
	})
	return target, st
}

func (r *rawFS) Unlink(cancel <-chan struct{}, h *gofuse.InHeader, name string) gofuse.Status {
	return r.do(cancel, func(ctx context.Context) error { return r.fs.Remove(ctx, fsys.Ino(h.NodeId), name) })
}

func (r *rawFS) Rmdir(cancel <-chan struct{}, h *gofuse.InHeader, name string) gofuse.Status {
	return r.do(cancel, func(ctx context.Context) error { return r.fs.Rmdir(ctx, fsys.Ino(h.NodeId), name) })
}

func (r *rawFS) Rename(cancel <-chan struct{}, in *gofuse.RenameIn, from, to string) gofuse.Status {
	const noReplace = 1
	if in.Flags&^noReplace != 0 {
		return gofuse.EINVAL
	}
	return r.do(cancel, func(ctx context.Context) error {
		return r.fs.Rename(ctx, fsys.Ino(in.NodeId), from, fsys.Ino(in.Newdir), to, in.Flags&noReplace != 0)
	})
}

func writes(flags uint32) bool { return flags&syscall.O_ACCMODE != syscall.O_RDONLY }

func (r *rawFS) open(cancel <-chan struct{}, ino fsys.Ino, flags uint32, out *gofuse.OpenOut) gofuse.Status {
	write := writes(flags)
	if write {
		out.Fh = fhWriter
	}
	return r.do(cancel, func(ctx context.Context) error { return r.fs.Open(ctx, ino, write) })
}

func (r *rawFS) Open(cancel <-chan struct{}, in *gofuse.OpenIn, out *gofuse.OpenOut) gofuse.Status {
	ino := fsys.Ino(in.NodeId)
	st := r.open(cancel, ino, in.Flags, out)
	if !st.Ok() {
		return st
	}
	if a, err := r.fs.Getattr(&gofuse.Context{Cancel: cancel}, ino); err == nil {
		now := version{a.Size, a.ModTime, a.Changed}
		r.mu.Lock()
		if old, ok := r.versions[ino]; ok && old == now {
			out.OpenFlags |= gofuse.FOPEN_KEEP_CACHE
		}
		r.versions[ino] = now
		r.mu.Unlock()
	}
	return gofuse.OK
}

func (r *rawFS) Create(cancel <-chan struct{}, in *gofuse.CreateIn, name string, out *gofuse.CreateOut) gofuse.Status {
	exclusive := in.Flags&syscall.O_EXCL != 0
	var a fsys.Attr
	st := r.do(cancel, func(ctx context.Context) (err error) {
		a, err = r.fs.Create(ctx, fsys.Ino(in.NodeId), name, in.Mode&0o7777, exclusive)
		// The file can be one the kernel did not know of yet, so O_TRUNC is ours to do.
		if err == nil && !exclusive && in.Flags&syscall.O_TRUNC != 0 && a.Size > 0 {
			a, err = r.fs.Setattr(ctx, a.Ino, fsys.SetAttr{Size: new(int64)})
		}
		return err
	})
	if !st.Ok() {
		return st
	}
	r.entry(a, &out.EntryOut)
	return r.open(cancel, a.Ino, in.Flags, &out.OpenOut)
}

func (r *rawFS) Read(cancel <-chan struct{}, in *gofuse.ReadIn, buf []byte) (gofuse.ReadResult, gofuse.Status) {
	buf = buf[:min(int(in.Size), len(buf))]
	done := 0
	// A short reply means end of file to the kernel, so fill the buffer.
	st := r.do(cancel, func(ctx context.Context) error {
		for done < len(buf) {
			n, eof, err := r.fs.Read(ctx, fsys.Ino(in.NodeId), buf[done:], int64(in.Offset)+int64(done))
			done += n
			if err != nil || eof {
				return err
			}
			if n == 0 {
				return syscall.EAGAIN
			}
		}
		return nil
	})
	return gofuse.ReadResultData(buf[:done]), st
}

func (r *rawFS) Write(cancel <-chan struct{}, in *gofuse.WriteIn, data []byte) (uint32, gofuse.Status) {
	ino, off := fsys.Ino(in.NodeId), int64(in.Offset)
	// The kernel places an append at the size it has cached, which is old when
	// the file grew or shrank elsewhere.
	appending := in.Flags&syscall.O_APPEND != 0 && in.WriteFlags&gofuse.WRITE_CACHE == 0
	st := r.do(cancel, func(ctx context.Context) error {
		if appending {
			a, err := r.fs.Getattr(ctx, ino)
			if err != nil {
				return err
			}
			if a.Size != off {
				off = a.Size
				defer r.notify(fsys.Event{Ino: ino})
			}
			appending = false
		}
		return r.fs.Write(ctx, ino, data, off)
	})
	if !st.Ok() {
		return 0, st
	}
	return uint32(len(data)), st
}

func (r *rawFS) sync(cancel <-chan struct{}, node uint64) gofuse.Status {
	return r.do(cancel, func(ctx context.Context) error { return r.fs.Sync(ctx, fsys.Ino(node)) })
}

// Flush runs on every close, and is the one place a failed save can still reach
// the program.
func (r *rawFS) Flush(cancel <-chan struct{}, in *gofuse.FlushIn) gofuse.Status {
	if in.Fh != fhWriter {
		return gofuse.OK
	}
	return r.sync(cancel, in.NodeId)
}

func (r *rawFS) Fsync(cancel <-chan struct{}, in *gofuse.FsyncIn) gofuse.Status {
	return r.sync(cancel, in.NodeId)
}

func (r *rawFS) Release(_ <-chan struct{}, in *gofuse.ReleaseIn) {
	r.fs.Release(context.Background(), fsys.Ino(in.NodeId), writes(in.Flags))
}

func (r *rawFS) Fallocate(<-chan struct{}, *gofuse.FallocateIn) gofuse.Status {
	return gofuse.Status(syscall.ENOTSUP)
}

func (r *rawFS) StatFs(cancel <-chan struct{}, _ *gofuse.InHeader, out *gofuse.StatfsOut) gofuse.Status {
	return r.do(cancel, func(ctx context.Context) error {
		s, err := r.fs.Statfs(ctx)
		const block = 4096
		out.Bsize, out.Frsize, out.NameLen = block, block, 255
		out.Blocks, out.Bfree, out.Bavail = s.Total/block, s.Free/block, s.Free/block
		out.Ffree = 1 << 30
		out.Files = s.Files + out.Ffree
		return err
	})
}

func (r *rawFS) OpenDir(<-chan struct{}, *gofuse.OpenIn, *gofuse.OpenOut) gofuse.Status {
	return gofuse.OK
}

func (r *rawFS) FsyncDir(<-chan struct{}, *gofuse.FsyncIn) gofuse.Status { return gofuse.OK }

func (r *rawFS) ReadDir(cancel <-chan struct{}, in *gofuse.ReadIn, out *gofuse.DirEntryList) gofuse.Status {
	return r.list(cancel, in, 32, func(name string, cookie uint64, a fsys.Attr) bool {
		return out.AddDirEntry(gofuse.DirEntry{Name: name, Ino: uint64(a.Ino), Mode: typeBits(a.Type), Off: cookie})
	})
}

func (r *rawFS) ReadDirPlus(cancel <-chan struct{}, in *gofuse.ReadIn, out *gofuse.DirEntryList) gofuse.Status {
	return r.list(cancel, in, 160, func(name string, cookie uint64, a fsys.Attr) bool {
		e := out.AddDirLookupEntry(gofuse.DirEntry{Name: name, Ino: uint64(a.Ino), Mode: typeBits(a.Type), Off: cookie})
		if e != nil && name != "." && name != ".." {
			r.entry(a, e)
		}
		return e != nil
	})
}

// list adds ".", ".." and the names after the offset until the reply is full.
// perName is the least a name takes in the reply.
func (r *rawFS) list(cancel <-chan struct{}, in *gofuse.ReadIn, perName int, add func(string, uint64, fsys.Attr) bool) gofuse.Status {
	dir, off := fsys.Ino(in.NodeId), in.Offset
	if off < 1 && !add(".", 1, fsys.Attr{Ino: dir, Type: fsys.Folder}) {
		return gofuse.OK
	}
	var parent fsys.Ino
	var entries []fsys.DirEntry
	after := off
	if after < fsys.FirstCookie {
		after = 0
	}
	st := r.do(cancel, func(ctx context.Context) (err error) {
		if off < 2 {
			if parent, err = r.fs.Parent(ctx, dir); err != nil {
				return err
			}
		}
		entries, _, err = r.fs.Readdir(ctx, dir, after, int(in.Size)/perName+1)
		return err
	})
	if !st.Ok() {
		return st
	}
	if off < 2 && !add("..", 2, fsys.Attr{Ino: parent, Type: fsys.Folder}) {
		return gofuse.OK
	}
	for _, e := range entries {
		if !add(e.Name, e.Cookie, e.Attr) {
			break
		}
	}
	return gofuse.OK
}
