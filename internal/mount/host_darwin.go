package mount

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bonito-labs/drive/internal/mount/fsys"
	"github.com/bonito-labs/drive/internal/mount/nfs"
	"github.com/bonito-labs/drive/internal/mount/points"
	"github.com/bonito-labs/drive/internal/mount/vfs"
)

func supported() error { return nil }

// left is always true: a new mount never has the name of an old one.
func left(points.Point, below) bool { return true }

func unmount(ctx context.Context, id string, force bool) error {
	err := nfs.Unmount(ctx, id, force)
	if err != nil && strings.Contains(err.Error(), "usy") {
		return syscall.EBUSY
	}
	return err
}

// news is a file that changed elsewhere.
type news struct {
	ino fsys.Ino
	at  time.Time
}

type nfsHost struct {
	files  *vfs.FS
	news   chan news
	quiet  chan struct{} // holds a token while refresh touches the folder
	server *nfs.Server
	done   chan struct{}
	stop   chan struct{}
	once   sync.Once
}

func attach(ctx context.Context, files *vfs.FS, dir string, opt Options) (host, error) {
	server, err := nfs.Serve(nfs.Options{
		FS: files, UID: uint32(os.Getuid()), GID: uint32(os.Getgid()), ReadOnly: opt.readOnly,
		Name: opt.Name, Browse: opt.Browse, Log: opt.Log,
	})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := server.Mount(ctx, dir); err != nil {
		// mount_nfs may have exposed the folder before reporting an error.
		at, lookup := points.Find(server.Source())
		undo := nfs.Unmount(context.WithoutCancel(ctx), server.Source(), true)
		if !opt.readOnly && (at != "" || lookup != nil || undo != nil) {
			err = errors.Join(err, errExposed)
		}
		return nil, errors.Join(err, lookup, undo, server.Close())
	}
	h := &nfsHost{
		files: files, server: server, news: make(chan news, 256), quiet: make(chan struct{}, 1),
		done: make(chan struct{}), stop: make(chan struct{}),
	}
	go h.watch()
	go h.refresh()
	return h, nil
}

// watch notices when someone ejects the volume.
func (h *nfsHost) watch() {
	for {
		select {
		case <-h.stop:
			return
		case <-time.After(2 * time.Second):
		}
		if dir, err := points.Find(h.server.Source()); err == nil && dir == "" {
			close(h.done)
			return
		}
	}
}

// notify has the kernel look at the file again. Without that it does so after
// up to a second, which is soon enough when there is too much news to keep up.
func (h *nfsHost) notify(e fsys.Event) {
	ino := e.Ino
	if e.Name != "" {
		ino = e.Parent
	}
	h.tell(news{ino, time.Now()})
}

func (h *nfsHost) tell(n news) {
	select {
	case h.news <- n:
	default:
	}
}

// refresh gives each changed file the owner it has already. That changes nothing,
// but the answer tells the kernel how the file is now, and tells programs that
// watch the file that something happened.
//
// The kernel must not hear of a new size while a program is in the middle of a
// read: it keeps whole pages, with zeros after the end, and that program would get
// the zeros for content. A program that opens the file asks by itself, so there
// is time to wait until nobody looks at it.
func (h *nfsHost) refresh() {
	uid := os.Getuid()
	for {
		var n news
		select {
		case <-h.stop:
			return
		case n = <-h.news:
		}
		rel, asked, ok := h.files.Path(n.ino)
		if !ok {
			continue
		}
		if time.Since(asked) < inUse && time.Since(n.at) < maxInUse {
			time.AfterFunc(inUse, func() { h.tell(n) })
			continue
		}
		select {
		case <-h.stop:
			return
		case h.quiet <- struct{}{}:
		}
		if dir, _ := points.Find(h.id()); dir != "" {
			os.Lchown(filepath.Join(dir, filepath.FromSlash(rel)), uid, -1)
		}
		<-h.quiet
	}
}

const (
	inUse    = 50 * time.Millisecond
	maxInUse = time.Second
)

func (h *nfsHost) id() string { return h.server.Source() }

func (h *nfsHost) gone() <-chan struct{} { return h.done }

func (h *nfsHost) detach(ctx context.Context, force bool) error {
	select {
	case h.quiet <- struct{}{}:
		defer func() { <-h.quiet }()
	case <-time.After(time.Second):
	}
	return unmount(ctx, h.id(), force)
}

func (h *nfsHost) close() error {
	h.once.Do(func() { close(h.stop) })
	return h.server.Close()
}
