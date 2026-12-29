package nfs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/mount/points"
)

// mountOptions were found by trial on macOS 27.
//   - soft, intr, deadtimeout: a dead server frees a process within 8 s and a
//     hung one within 16 s.
//   - timeo, retrans: fsync and close wait at most about 11 s for COMMIT and
//     then report success. Smaller values cut that to 4 s; larger ones make a
//     hung server hold processes for 35 s or more.
//   - mutejukebox: "try later" is normal here and must not warn of a dead server.
//   - actimeo=1, nonegnamecache: changes made behind the mount are seen.
func (s *Server) mountOptions() string {
	opts := fmt.Sprintf("vers=3,tcp,port=%d,mountport=%d,soft,intr,locallocks,nfc,rdirplus,"+
		"rsize=%d,wsize=%d,dsize=65536,readahead=3,actimeo=1,nonegnamecache,"+
		"timeo=20,retrans=2,deadtimeout=10,mutejukebox", s.Port(), s.Port(), maxIO, maxIO)
	if s.opt.ReadOnly {
		opts += ",rdonly"
	}
	if !s.opt.Browse {
		opts += ",nobrowse"
	}
	return opts
}

// Mount mounts the server on an empty folder. A Server can be mounted once.
func (s *Server) Mount(ctx context.Context, dir string) error {
	if err := run(ctx, "/sbin/mount_nfs", "-o", s.mountOptions(), s.Source(), dir); err != nil {
		return err
	}
	if at, err := points.Find(s.Source()); err != nil || at == "" {
		return errors.Join(fmt.Errorf("nfs: %s is not mounted after mount_nfs", dir), err)
	}
	return nil
}

// run is replaced by tests.
var run = func(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("nfs: %s: %w: %s", filepath.Base(name), err, strings.TrimSpace(out.String()))
	}
	return nil
}

// Unmount takes away the mount with this Source, and nothing else. It does
// nothing when that is gone.
func Unmount(ctx context.Context, source string, force bool) error {
	flags, words := []string(nil), []string{"unmount"}
	if force {
		flags, words = []string{"-f"}, []string{"unmount", "force"}
	}
	dir, err := points.Mine(source)
	if err != nil || dir == "" {
		return err
	}
	first := run(ctx, "/sbin/umount", append(flags, dir)...)
	if first == nil {
		return nil
	}
	if dir, err = points.Mine(source); err != nil || dir == "" {
		return err
	}
	if err := run(ctx, "/usr/sbin/diskutil", append(words, dir)...); err != nil {
		return errors.Join(first, err)
	}
	return nil
}

// Source names a mount of this server in the mount table. No two are the same.
func (s *Server) Source() string { return "127.0.0.1:" + s.export }
