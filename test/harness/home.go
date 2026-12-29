//go:build unix

package harness

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Home is one client machine: a throwaway home folder and the processes run in
// it. Nothing from the real home or the caller's BONITO_ settings reaches them.
type Home struct {
	Dir    string // HOME
	Bonito string // BONITO_HOME
	Bin    string

	mu    sync.Mutex
	env   map[string]string
	procs []*Proc
}

// ExitError is a command that ran and failed.
type ExitError struct {
	Args   []string
	Exit   int
	Stderr string
}

func (e *ExitError) Error() string {
	return fmt.Sprintf("bonito %s: exit %d: %s", strings.Join(e.Args, " "), e.Exit, strings.TrimSpace(e.Stderr))
}

// NewHome makes an empty client machine that runs bin.
func NewHome(bin string) (*Home, error) {
	dir, err := os.MkdirTemp("", "bonito-home-")
	if err != nil {
		return nil, err
	}
	// Mount tables show resolved paths.
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return nil, err
	}
	h := &Home{Dir: dir, Bonito: filepath.Join(dir, "bonito-home"), Bin: bin, env: map[string]string{}}
	for _, sub := range []string{h.Bonito, filepath.Join(dir, "tmp")} {
		if err := os.MkdirAll(sub, 0o700); err != nil {
			return nil, err
		}
	}
	if err := watch("home", dir); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	return h, nil
}

// Setenv adds to the environment of later commands.
func (h *Home) Setenv(key, value string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.env[key] = value
}

// Environ is the whole environment of a command run here.
func (h *Home) Environ() []string {
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + h.Dir,
		EnvHome + "=" + h.Bonito,
		"TMPDIR=" + filepath.Join(h.Dir, "tmp"),
		"XDG_CONFIG_HOME=" + filepath.Join(h.Dir, ".config"),
		"XDG_DATA_HOME=" + filepath.Join(h.Dir, ".local", "share"),
		"XDG_CACHE_HOME=" + filepath.Join(h.Dir, ".cache"),
		"LANG=C.UTF-8",
		// A volume the Finder shows is a window on a person's desktop.
		"BONITO_NOBROWSE=1",
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for k, v := range h.env {
		env = append(env, k+"="+v)
	}
	return env
}

// Start runs a long command. Cleanup ends it if the caller has not.
func (h *Home) Start(args ...string) (*Proc, error) { return h.StartInput(nil, args...) }

// StartInput is Start with standard input.
func (h *Home) StartInput(stdin io.Reader, args ...string) (*Proc, error) {
	p, err := start(h.Bin, h.Environ(), stdin, args)
	if err != nil {
		return nil, err
	}
	h.mu.Lock()
	h.procs = append(h.procs, p)
	h.mu.Unlock()
	return p, nil
}

// Exec runs another program as this machine. What it leaves running is found
// and killed by Cleanup, as with bonito itself.
func (h *Home) Exec(ctx context.Context, name string, args ...string) (stdout, stderr string, exit int, err error) {
	p, err := start(name, h.Environ(), nil, args)
	if err != nil {
		return "", "", -1, err
	}
	h.mu.Lock()
	h.procs = append(h.procs, p)
	h.mu.Unlock()
	select {
	case <-p.done:
	case <-ctx.Done():
		err = errors.Join(ctx.Err(), p.Kill())
		return p.Stdout(), p.Stderr(), -1, err
	}
	return p.Stdout(), p.Stderr(), p.Exit(), nil
}

// Mount shows a drive in dir, which has to be inside the home so that the
// watchdog can take it away if this process dies.
func (h *Home) Mount(ctx context.Context, drive, dir string) error {
	if !strings.HasPrefix(dir, h.Dir+"/") {
		return fmt.Errorf("%s is not inside %s", dir, h.Dir)
	}
	stdout, stderr, exit, err := h.Run(ctx, MountArgs(drive, dir)...)
	if err != nil {
		return err
	}
	if exit != 0 {
		return &ExitError{Args: MountArgs(drive, dir), Exit: exit, Stderr: stdout + stderr}
	}
	points, err := h.Mounts()
	if err != nil {
		return err
	}
	if !slices.Contains(points, dir) {
		return fmt.Errorf("bonito mount succeeded but nothing is mounted on %s", dir)
	}
	return nil
}

// Unmount takes away everything mounted inside the home, asking bonito first
// and forcing what stays.
func (h *Home) Unmount() error {
	points, err := h.Mounts()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	var errs []error
	for _, point := range points {
		polite, stop := context.WithTimeout(ctx, 60*time.Second)
		_, stderr, exit, err := h.Run(polite, UnmountArgs(point)...)
		stop()
		left, lerr := h.Mounts()
		if lerr == nil && !slices.Contains(left, point) {
			continue
		}
		errs = append(errs, fmt.Errorf("bonito unmount %s left it mounted: exit %d: %s %w", point, exit, strings.TrimSpace(stderr), errors.Join(err, lerr)))
		force := []string{"umount", "-f", point}
		if runtime.GOOS == "linux" {
			force = []string{"fusermount", "-uz", point}
		}
		if out, err := exec.CommandContext(ctx, force[0], force[1:]...).CombinedOutput(); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w: %s", strings.Join(force, " "), err, out))
		}
	}
	return errors.Join(errs...)
}

// Run runs a command to its end. err is set only if it did not run or ctx
// ended first; a failing command has a non-zero exit and a nil err.
func (h *Home) Run(ctx context.Context, args ...string) (stdout, stderr string, exit int, err error) {
	return h.RunInput(ctx, nil, args...)
}

// RunInput is Run with standard input.
func (h *Home) RunInput(ctx context.Context, stdin io.Reader, args ...string) (stdout, stderr string, exit int, err error) {
	p, err := h.StartInput(stdin, args...)
	if err != nil {
		return "", "", -1, err
	}
	select {
	case <-p.done:
	case <-ctx.Done():
		err = errors.Join(ctx.Err(), p.Kill())
		return p.Stdout(), p.Stderr(), -1, err
	}
	var exited *exec.ExitError
	if p.err != nil && !errors.As(p.err, &exited) && !errors.Is(p.err, exec.ErrWaitDelay) {
		err = p.err
	}
	return p.Stdout(), p.Stderr(), p.Exit(), err
}

// Mounts lists what is mounted inside the home.
func (h *Home) Mounts() ([]string, error) { return mountsUnder(h.Dir) }

func mountsUnder(dir string) ([]string, error) {
	var points []string
	if runtime.GOOS == "linux" {
		data, err := os.ReadFile("/proc/self/mounts")
		if err != nil {
			return nil, err
		}
		for line := range strings.Lines(string(data)) {
			if f := strings.Fields(line); len(f) > 1 {
				points = append(points, unescapeMount(f[1]))
			}
		}
	} else {
		data, err := exec.Command("mount").Output()
		if err != nil {
			return nil, fmt.Errorf("mount: %w", err)
		}
		for line := range strings.Lines(string(data)) {
			_, rest, ok := strings.Cut(line, " on ")
			if end := strings.LastIndex(rest, " ("); ok && end >= 0 {
				points = append(points, rest[:end])
			}
		}
	}
	var under []string
	for _, point := range points {
		if point == dir || strings.HasPrefix(point, dir+"/") {
			under = append(under, point)
		}
	}
	return under, nil
}

// unescapeMount undoes the octal escapes of /proc/self/mounts.
func unescapeMount(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				out.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		out.WriteByte(s[i])
	}
	return out.String()
}

// Cleanup kills every process run here, then removes the folder. It refuses to
// remove a folder that still has something mounted in it, because removing
// through a mount would delete the files of the drive.
func (h *Home) Cleanup() error {
	errs := []error{h.Unmount()}
	h.mu.Lock()
	procs := h.procs
	h.procs = nil
	h.mu.Unlock()
	for _, p := range procs {
		errs = append(errs, p.Kill())
	}
	errs = append(errs, killStrays(h.Dir))
	mounted, err := h.Mounts()
	if err != nil {
		return errors.Join(append(errs, err, fmt.Errorf("left %s: cannot tell what is mounted in it", h.Dir))...)
	}
	if len(mounted) > 0 {
		return errors.Join(append(errs, fmt.Errorf("left %s: still mounted: %s", h.Dir, strings.Join(mounted, ", ")))...)
	}
	return errors.Join(append(errs, os.RemoveAll(h.Dir))...)
}
