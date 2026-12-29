package mount

import (
	"context"
	"errors"
	"io/fs"
	"os"

	"github.com/bonito-labs/drive/internal/mount/fsys"
	"github.com/bonito-labs/drive/internal/mount/fuse"
	"github.com/bonito-labs/drive/internal/mount/points"
	"github.com/bonito-labs/drive/internal/mount/vfs"
)

func supported() error { return nil }

// left tells a mount that a dead process left behind from a later one that got
// its number: that one is alive, or it is elsewhere while the folder is still there.
func left(p points.Point, b below) bool {
	if !fuse.Dead(p.Dir) {
		return false
	}
	_, err := os.Lstat(b.Dir)
	return p.Dir == b.Dir || errors.Is(err, fs.ErrNotExist)
}

func unmount(ctx context.Context, id string, force bool) error { return fuse.Unmount(ctx, id, force) }

type fuseHost struct {
	server *fuse.Server
	done   chan struct{}
}

func attach(_ context.Context, files *vfs.FS, dir string, opt Options) (host, error) {
	server, err := fuse.Mount(fuse.Options{
		FS: files, UID: uint32(os.Getuid()), GID: uint32(os.Getgid()), ReadOnly: files.Status().ReadOnly,
		Name: opt.Name, Log: opt.Log,
	}, dir)
	if err != nil {
		return nil, err
	}
	h := &fuseHost{server: server, done: make(chan struct{})}
	go func() {
		server.Wait()
		close(h.done)
	}()
	return h, nil
}

func (h *fuseHost) notify(e fsys.Event) { h.server.Notify(e) }

func (h *fuseHost) id() string { return h.server.Device() }

func (h *fuseHost) gone() <-chan struct{} { return h.done }

func (h *fuseHost) detach(ctx context.Context, force bool) error {
	return h.server.Unmount(ctx, force)
}

func (h *fuseHost) close() error { return nil }
