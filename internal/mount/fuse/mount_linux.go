package fuse

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bonito-labs/drive/internal/mount/fsys"
	"github.com/bonito-labs/drive/internal/mount/points"
	gofuse "github.com/hanwen/go-fuse/v2/fuse"
)

// Server is a running mount.
type Server struct {
	dir     string
	device  string
	kernel  *gofuse.Server
	raw     *rawFS
	events  *queue
	done    chan struct{}
	dropped sync.Once
}

// Mount mounts opt.FS on dir and returns when the mount is usable.
func Mount(opt Options, dir string) (*Server, error) {
	if opt.FS == nil {
		return nil, errors.New("mount: no file system given")
	}
	if opt.AttrTimeout <= 0 {
		opt.AttrTimeout = time.Second
	}
	if opt.Log == nil {
		opt.Log = func(string, ...any) {}
	}
	if opt.Name == "" {
		opt.Name = "bonito"
	}
	dir = points.Real(dir)
	if _, mounted, err := points.On(dir); err != nil {
		return nil, err
	} else if mounted {
		return nil, fmt.Errorf("mount %s: already mounted, unmount it first", dir)
	}
	if st, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("mount: %w", err)
	} else if !st.IsDir() {
		return nil, fmt.Errorf("mount %s: %w", dir, syscall.ENOTDIR)
	}
	if _, err := os.Stat("/dev/fuse"); errors.Is(err, fs.ErrNotExist) {
		return nil, errors.New("mount: /dev/fuse is missing. Install the fuse3 package and load the fuse kernel module (a container also needs --device /dev/fuse)")
	}
	root := os.Geteuid() == 0
	if !root {
		if _, err := fusermount(); err != nil {
			return nil, err
		}
	}

	s := &Server{dir: dir, events: newQueue(4096), done: make(chan struct{})}
	s.raw = newRawFS(opt, s.Notify)
	mo := &gofuse.MountOptions{
		FsName:        opt.Name,
		Name:          strings.TrimPrefix(points.LinuxType, "fuse."),
		Options:       []string{"default_permissions"},
		MaxWrite:      1 << 20,
		MaxBackground: 64,
		DisableXAttrs: true,
		DirectMount:   root,
		Logger:        log.New(logWriter(opt.Log), "fuse: ", 0),
	}
	if opt.ReadOnly {
		mo.Options = append(mo.Options, "ro")
		mo.DirectMountFlags = syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_RDONLY
	}
	before, err := points.List()
	if err != nil {
		return nil, err
	}
	s.kernel, err = gofuse.NewServer(s.raw, dir, mo)
	if err != nil {
		return nil, fmt.Errorf("mount %s: %w", dir, err)
	}
	if p, _, err := points.On(dir); err == nil && p.Ours && !slices.Contains(before, p) {
		s.device = p.ID
	}
	go func() {
		s.kernel.Serve()
		close(s.done)
	}()
	go s.notifyLoop()
	err = s.kernel.WaitMount()
	if err == nil && s.device == "" {
		err = errors.New("it is not in the table of mounts")
	}
	if err != nil {
		_ = Unmount(context.Background(), s.device, true)
		return nil, fmt.Errorf("mount %s: %w", dir, err)
	}
	return s, nil
}

// Device names the mount in the table of mounts, until it is gone.
func (s *Server) Device() string { return s.device }

// Dead says whether the process that served the mount on dir is gone.
func Dead(dir string) bool {
	var st syscall.Statfs_t
	return errors.Is(syscall.Statfs(dir, &st), syscall.ENOTCONN)
}

type logWriter func(string, ...any)

func (w logWriter) Write(p []byte) (int, error) {
	w("%s", strings.TrimSuffix(string(p), "\n"))
	return len(p), nil
}

// Notify tells the kernel that something changed other than through it.
func (s *Server) Notify(ev fsys.Event) {
	if ev.Ino != 0 {
		s.raw.forgetVersion(ev.Ino)
	}
	if !s.events.push(ev) {
		s.dropped.Do(func() { s.raw.opt.Log("fuse: too many changes at once, some show only after the cache timeout") })
	}
}

func (s *Server) notifyLoop() {
	for {
		select {
		case <-s.done:
			return
		case <-s.events.wake:
		}
		for _, ev := range s.events.take() {
			// ENOENT only says that the kernel had nothing cached.
			if ev.Name != "" {
				s.kernel.EntryNotify(uint64(ev.Parent), ev.Name)
			}
			if ev.Ino != 0 {
				s.kernel.InodeNotify(uint64(ev.Ino), 0, 0)
			}
		}
	}
}

// Wait returns when the mount is gone.
func (s *Server) Wait() { <-s.done }

// Unmount removes the mount. A busy mount returns syscall.EBUSY unless force,
// which detaches it at once and leaves open files to be closed by their owners.
func (s *Server) Unmount(ctx context.Context, force bool) error {
	select {
	case <-s.done: // and another mount may have the number of this one now
		return nil
	default:
	}
	if err := Unmount(ctx, s.device, force); err != nil {
		return err
	}
	if !force {
		select {
		case <-s.done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.raw.stop()
	select {
	case <-s.done:
	case <-ctx.Done():
	case <-time.After(time.Second):
	}
	return nil
}

// Unmount takes away the mount with this Device, also when its process is gone,
// and nothing else. It does nothing when that mount is gone.
func Unmount(ctx context.Context, device string, force bool) error {
	dir, err := points.Mine(device)
	if err != nil || dir == "" {
		return err
	}
	if os.Geteuid() == 0 {
		flags := 0
		if force {
			flags = syscall.MNT_DETACH
		}
		err := unmount(dir, flags)
		if err == nil {
			return nil
		}
		if !errors.Is(err, syscall.EPERM) {
			return fmt.Errorf("unmount %s: %w", dir, err)
		}
	}
	bin, err := fusermount()
	if err != nil {
		return err
	}
	args := []string{"-u"}
	if force {
		args = append(args, "-z")
	}
	cmd := exec.CommandContext(ctx, bin, append(args, "--", dir)...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := output(cmd)
	if err == nil {
		return nil
	}
	if strings.Contains(string(out), "busy") {
		return fmt.Errorf("unmount %s: %w", dir, syscall.EBUSY)
	}
	return fmt.Errorf("unmount %s: %w: %s", dir, err, strings.TrimSpace(string(out)))
}

// Tests replace these.
var (
	unmount = syscall.Unmount
	output  = (*exec.Cmd).CombinedOutput
)

func fusermount() (string, error) {
	for _, name := range []string{"fusermount3", "fusermount"} {
		if path, err := exec.LookPath(name); err == nil {
			return path, nil
		}
	}
	return "", errors.New("fusermount3 was not found. Install the fuse3 package")
}
