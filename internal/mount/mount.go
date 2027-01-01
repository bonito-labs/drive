// Package mount shows a drive as a folder of this computer.
package mount

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/mount/fsys"
	"github.com/bonito-labs/drive/internal/mount/points"
	"github.com/bonito-labs/drive/internal/mount/vfs"
)

// Options says which drive to show and where.
type Options struct {
	// Connect opens the drive. It is called again after the server refused the
	// sign-in, so that a new one is picked up.
	Connect func(ctx context.Context) (api.Drive, error)
	Session string // session of the programs making changes through this mount
	Dir     string // empty or missing folder to show the drive in
	State   string // private folder for unsent changes and cached content
	Cache   int64  // bytes of content to keep on this disk; 0 means 10 GiB
	Name    string // shown as the name of the volume
	Browse  bool   // show the volume in the Finder
	Log     func(format string, args ...any)

	AppendLogs []string // paths of independent line logs, relative to Dir

	// BeforeAttach makes a writable Mac mount discoverable before attachment.
	// Its undo function runs if setup fails before the folder is exposed.
	BeforeAttach func() (undo func() error, err error)

	readOnly bool // use the same access snapshot for the marker and NFS
}

// Mount is a drive shown in a folder.
type Mount struct {
	mu    sync.Mutex
	below below // Dir is where it was last seen
	state string
	files *vfs.FS
	host  host
	log   func(string, ...any)

	session          *os.File
	detached, forced bool
}

// host is the part of the operating system that shows the files.
type host interface {
	// notify passes on a change that did not come through the folder.
	notify(fsys.Event)
	// gone closes when the folder is not mounted any more.
	gone() <-chan struct{}
	id() string // in the table of mounts, also after this process is gone
	detach(ctx context.Context, force bool) error
	close() error
}

// ErrInUse means that a program still uses the folder.
var ErrInUse = errors.New("A program is still using the folder. Close its files and terminals there, or add --force.")

// ErrMounted means that another process shows this drive.
var ErrMounted = vfs.ErrBusy

// A host that saw the folder exposed before setup failed cannot rule out writes.
var errExposed = errors.New("The folder may have been available briefly. Check your last save.")

// Start shows the drive in the folder until Stop. Once the drive was mounted
// here before, it also works without the server.
func Start(ctx context.Context, opt Options) (*Mount, error) {
	return startWithHost(ctx, opt, attach)
}

func startWithHost(ctx context.Context, opt Options, show func(context.Context, *vfs.FS, string, Options) (host, error)) (*Mount, error) {
	if opt.Log == nil {
		opt.Log = func(string, ...any) {}
	}
	if err := supported(); err != nil {
		return nil, err
	}
	dir, err := filepath.Abs(opt.Dir)
	if err != nil {
		return nil, err
	}
	if err := Allowed(dir); err != nil {
		return nil, err
	}
	m := &Mount{state: opt.State, log: opt.Log}
	ready := make(chan struct{})
	l := &line{connect: opt.Connect}
	m.files, err = vfs.Open(ctx, vfs.Options{
		Drive: l, Own: l.own, Session: opt.Session, AppendLogs: opt.AppendLogs, Dir: opt.State, Cache: opt.Cache, Log: opt.Log,
		Notify: func(e fsys.Event) {
			select {
			case <-ready:
				m.host.notify(e)
			default: // the kernel knows nothing yet
			}
		},
	})
	if err != nil {
		return nil, err
	}
	// Only now is it sure that no other process serves this folder.
	if m.below.Dir, m.below.Made, err = prepare(ctx, dir, opt.State); err != nil {
		m.files.Close()
		return nil, err
	}
	folder, err := os.Open(m.below.Dir)
	var undo func() error
	if err == nil {
		defer folder.Close()
		opt.readOnly = !m.files.Drive().Write
		if !opt.readOnly {
			m.session, err = markSession(opt.State)
		}
		if err == nil && m.session != nil && opt.BeforeAttach != nil {
			undo, err = opt.BeforeAttach()
		}
		if err == nil {
			m.host, err = show(ctx, m.files, m.below.Dir, opt)
		}
	}
	if err != nil {
		unused := !errors.Is(err, errExposed)
		if unused && undo != nil {
			err = errors.Join(err, undo())
		}
		m.tidy()
		return nil, errors.Join(err, m.files.Close(), m.endSession(unused))
	}
	m.below.ID = m.host.id()
	if err := m.below.close(folder, opt.State); err != nil {
		opt.Log("a crash of this process will leave %s mounted or open for writing: %v", m.below.Dir, err)
	}
	close(ready)
	return m, nil
}

// Clear removes the mount that a process which died left behind, and gives the
// folder back. It must not run while a process uses the private folder.
func Clear(ctx context.Context, state string) error {
	b, err := readBelow(state)
	if err != nil || b.ID == "" {
		return err
	}
	dir, err := points.Find(b.ID)
	if err != nil {
		return err
	}
	if p := (points.Point{ID: b.ID, Dir: dir, Ours: true}); dir != "" && left(p, b) {
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		if err := unmount(ctx, b.ID, true); err != nil {
			return err
		}
		b.Dir = dir
	}
	return b.open(state)
}

// Mounted says whether something is mounted on dir, without touching it.
func Mounted(dir string) (bool, error) {
	_, on, err := points.On(dir)
	return on, err
}

// Detach unmounts the drive that is shown in dir, also when the process that
// served it is dead. It takes nothing away that Bonito did not mount.
func Detach(ctx context.Context, dir string, force bool) error {
	p, on, err := points.On(dir)
	if err != nil || !on {
		return err
	}
	if !p.Ours {
		return fmt.Errorf("%s was not mounted by Bonito, so it stays.", dir)
	}
	return unmount(ctx, p.ID, force)
}

// prepare makes sure that there is an empty folder, and returns its real path.
func prepare(ctx context.Context, dir, state string) (path string, made bool, err error) {
	if err := Clear(ctx, state); err != nil {
		return "", false, fmt.Errorf("The last mount of this drive cannot be removed: %w", err)
	}
	if err := free(dir); err != nil {
		return "", false, err
	}
	// Keep cleanup independent of parent links even when the folder is new.
	dir = real(dir)
	list, err := os.ReadDir(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return dir, true, os.MkdirAll(dir, 0o700)
	case errors.Is(err, syscall.ENOTDIR):
		return "", false, fmt.Errorf("%s is a file. Choose an empty or new folder.", dir)
	case err != nil:
		return "", false, err
	}
	for _, e := range list {
		if e.Name() != ".DS_Store" {
			return "", false, fmt.Errorf("%s is not empty. Choose an empty or new folder.", dir)
		}
	}
	return dir, false, nil
}

func (m *Mount) tidy() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.below.open(m.state); err != nil && !errors.Is(err, fs.ErrNotExist) {
		m.log("cannot give %s back: %v", m.below.Dir, err)
	}
}

// Dir is where the folder is now.
func (m *Mount) Dir() string {
	dir, _ := points.Find(m.host.id())
	m.mu.Lock()
	defer m.mu.Unlock()
	if dir != "" {
		m.below.Dir = dir
	}
	return m.below.Dir
}

// Status says how things are.
func (m *Mount) Status() vfs.Status { return m.files.Status() }

// Left lists the changes that Close could not send, and which of them are files
// that are not whole on this computer.
func (m *Mount) Left() (all, cut []string) { return m.files.Left() }

// Drive describes the drive as last seen.
func (m *Mount) Drive() api.DriveInfo { return m.files.Drive() }

// Gone closes when someone else unmounted the folder.
func (m *Mount) Gone() <-chan struct{} { return m.host.gone() }

// Detach takes the folder away. It fails with ErrInUse, and changes nothing,
// when a program uses the folder and force is false.
func (m *Mount) Detach(ctx context.Context, force bool) error {
	m.Dir()
	err := m.host.detach(ctx, force)
	if err == nil {
		m.mu.Lock()
		m.detached, m.forced = true, m.forced || force
		m.mu.Unlock()
	}
	if errors.Is(err, syscall.EBUSY) {
		return ErrInUse
	}
	return err
}

// Close sends what it can until ctx ends and returns how many changes are left.
// Those stay on this disk and go out after the next Start. The folder must be
// detached: a program would wait for a server that is not there any more.
func (m *Mount) Close(ctx context.Context) (left int, err error) {
	m.mu.Lock()
	detached, forced := m.detached, m.forced
	m.mu.Unlock()
	select {
	case <-m.Gone(): // ejected in Finder
		detached = true
	default:
	}
	left = m.files.Flush(ctx)
	err = m.host.close()
	m.tidy() // give back the folder while we still hold the journal lock
	err = errors.Join(err, m.files.Close())
	return left, errors.Join(err, m.endSession(detached && !forced && err == nil))
}

// Remove the marker while it is still locked so a normal unmount never
// briefly looks like a crash. Unsent journal entries have their own status.
func (m *Mount) endSession(clean bool) error {
	if m.session == nil {
		return nil
	}
	var err error
	if clean {
		err = os.Remove(m.session.Name())
	}
	return errors.Join(err, m.session.Close())
}
