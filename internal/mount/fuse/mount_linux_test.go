package fuse

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/mount/fsys"
	"github.com/bonito-labs/drive/internal/mount/localdir"
	"github.com/bonito-labs/drive/internal/mount/points"
	"golang.org/x/sys/unix"
)

// The test binary is also the server that gets killed or runs as another user,
// and the program that uses mmap: a page fault on our own mount inside the
// serving process can stall the Go runtime.
func TestMain(m *testing.M) {
	var err error
	switch args := os.Args; os.Getenv("BONITO_FUSE_HELPER") {
	case "":
		os.Exit(m.Run())
	case "serve":
		err = serve(args[1], args[2])
	case "unmount":
		err = Unmount(context.Background(), device(args[1]), args[2] == "force")
		if errors.Is(err, syscall.EBUSY) {
			os.Exit(3)
		}
	case "mmap":
		err = mmapWrite(args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func serve(back, dir string) error {
	lfs, err := localdir.New(back)
	if err != nil {
		return err
	}
	s, err := Mount(Options{FS: lfs, UID: uint32(os.Getuid()), GID: uint32(os.Getgid()), Log: func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) }}, dir)
	if err != nil {
		return err
	}
	fmt.Println("ready")
	s.Wait()
	return nil
}

func mmapWrite(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	const size = 1 << 20
	if err := f.Truncate(size); err != nil {
		return err
	}
	m, err := unix.Mmap(int(f.Fd()), 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		return err
	}
	for i := range m {
		m[i] = byte(i % 251)
	}
	if err := unix.Msync(m, unix.MS_SYNC); err != nil {
		return err
	}
	got := make([]byte, size)
	if _, err := f.ReadAt(got, 0); err != nil {
		return err
	}
	if !bytes.Equal(got, m) {
		return errors.New("read differs from the mapping")
	}
	// Written again and left to unmap and close to carry out.
	m[0], m[size-1] = 'A', 'Z'
	return unix.Munmap(m)
}

type env struct {
	dir, back string
	s         *Server
}

func (e env) p(name string) string { return filepath.Join(e.dir, name) }
func (e env) b(name string) string { return filepath.Join(e.back, name) }

func needMount(t *testing.T) {
	t.Helper()
	if os.Getenv("BONITO_TEST_MOUNT") != "1" {
		t.Skip("set BONITO_TEST_MOUNT=1 to mount for real")
	}
}

func setup(t *testing.T, opt Options, wrap func(fsys.FS) fsys.FS) env {
	t.Helper()
	needMount(t)
	e := env{dir: t.TempDir(), back: t.TempDir()}
	lfs, err := localdir.New(e.back)
	must(t, err)
	opt.FS = lfs
	if wrap != nil {
		opt.FS = wrap(lfs)
	}
	opt.UID, opt.GID = uint32(os.Getuid()), uint32(os.Getgid())
	opt.Log = t.Logf
	e.s, err = Mount(opt, e.dir)
	must(t, err)
	t.Cleanup(func() {
		must(t, e.s.Unmount(context.Background(), true))
		lfs.Close()
	})
	return e
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func want(t *testing.T, path, content string) {
	t.Helper()
	got, err := os.ReadFile(path)
	must(t, err)
	if string(got) != content {
		t.Fatalf("%s = %q, want %q", path, got, content)
	}
}

func sh(t *testing.T, dir, script string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-euo", "pipefail", "-c", script)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s\n%s", err, script, out)
	}
	return string(out)
}

func ino(t *testing.T, path string) fsys.Ino {
	t.Helper()
	var st syscall.Stat_t
	must(t, syscall.Lstat(path, &st))
	return fsys.Ino(st.Ino)
}

func TestFiles(t *testing.T) {
	e := setup(t, Options{}, nil)

	data := make([]byte, 100<<20)
	rand.NewChaCha8([32]byte{1}).Read(data)
	must(t, os.WriteFile(e.p("big"), data, 0o644))
	for _, path := range []string{e.b("big"), e.p("big"), e.p("big")} {
		got, err := os.ReadFile(path)
		must(t, err)
		if sha256.Sum256(got) != sha256.Sum256(data) {
			t.Fatalf("%s: hash differs", path)
		}
	}

	must(t, os.WriteFile(e.p("a"), []byte("one"), 0o644))
	f, err := os.OpenFile(e.p("a"), os.O_APPEND|os.O_WRONLY, 0)
	must(t, err)
	_, err = f.WriteString("two")
	must(t, err)
	want(t, e.p("a"), "onetwo")
	// Grown elsewhere, with nothing to tell the kernel.
	sh(t, e.back, "printf three >> a")
	_, err = f.WriteString("four")
	must(t, err)
	must(t, f.Close())
	want(t, e.b("a"), "onetwothreefour")

	must(t, os.Truncate(e.p("a"), 3))
	want(t, e.p("a"), "one")
	f, err = os.OpenFile(e.p("a"), os.O_RDWR, 0)
	must(t, err)
	must(t, f.Truncate(5))
	must(t, f.Close())
	want(t, e.b("a"), "one\x00\x00")
	must(t, os.WriteFile(e.p("a"), []byte("new"), 0o644))
	want(t, e.b("a"), "new")
	if _, err := os.OpenFile(e.p("a"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644); !errors.Is(err, syscall.EEXIST) {
		t.Fatalf("O_EXCL: %v", err)
	}

	must(t, os.WriteFile(e.p("old"), []byte("old content"), 0o644))
	must(t, os.WriteFile(e.p("new"), []byte("new content"), 0o644))
	held, err := os.Open(e.p("old"))
	must(t, err)
	defer held.Close()
	if err := unix.Renameat2(unix.AT_FDCWD, e.p("new"), unix.AT_FDCWD, e.p("old"), unix.RENAME_NOREPLACE); !errors.Is(err, syscall.EEXIST) {
		t.Fatalf("RENAME_NOREPLACE: %v", err)
	}
	if err := unix.Renameat2(unix.AT_FDCWD, e.p("new"), unix.AT_FDCWD, e.p("old"), unix.RENAME_EXCHANGE); !errors.Is(err, syscall.EINVAL) {
		t.Fatalf("RENAME_EXCHANGE: %v", err)
	}
	must(t, os.Rename(e.p("new"), e.p("old")))
	want(t, e.p("old"), "new content")
	got, err := io.ReadAll(held)
	must(t, err)
	if string(got) != "old content" {
		t.Fatalf("replaced open file reads %q", got)
	}

	gone, err := os.OpenFile(e.p("gone"), os.O_CREATE|os.O_RDWR, 0o644)
	must(t, err)
	_, err = gone.WriteString("before")
	must(t, err)
	must(t, os.Remove(e.p("gone")))
	_, err = gone.WriteString(" after")
	must(t, err)
	buf := make([]byte, 12)
	_, err = gone.ReadAt(buf, 0)
	must(t, err)
	st, err := gone.Stat()
	must(t, err)
	if string(buf) != "before after" || st.Size() != 12 {
		t.Fatalf("unlinked file: %q, size %d", buf, st.Size())
	}
	must(t, gone.Close())

	a, err := os.OpenFile(e.p("a"), os.O_RDWR, 0)
	must(t, err)
	defer a.Close()
	if err := unix.Fallocate(int(a.Fd()), 0, 0, 100); !errors.Is(err, syscall.ENOTSUP) {
		t.Fatalf("fallocate: %v", err)
	}
	if _, err := unix.Getxattr(e.p("a"), "user.x", nil); !errors.Is(err, syscall.ENOTSUP) {
		t.Fatalf("getxattr: %v", err)
	}
	var s syscall.Statfs_t
	must(t, syscall.Statfs(e.dir, &s))
	if s.Blocks == 0 || s.Bavail == 0 {
		t.Fatalf("statfs: %+v", s)
	}
}

func TestReaddirWhileDeleting(t *testing.T) {
	e := setup(t, Options{}, nil)
	sh(t, e.back, "mkdir d && cd d && seq 1 3000 | xargs touch")
	d, err := os.Open(e.p("d"))
	must(t, err)
	defer d.Close()
	seen := map[string]bool{}
	for {
		names, err := d.Readdirnames(100)
		if err == io.EOF {
			break
		}
		must(t, err)
		for _, n := range names {
			if seen[n] {
				t.Fatalf("%s listed twice", n)
			}
			seen[n] = true
			must(t, os.Remove(e.p("d/"+n)))
		}
	}
	if len(seen) != 3000 {
		t.Fatalf("saw %d of 3000", len(seen))
	}
}

func TestTools(t *testing.T) {
	e := setup(t, Options{}, nil)
	for name, script := range map[string]string{
		"rm": "mkdir many && cd many && seq 1 2000 | xargs touch && test $(ls | wc -l) = 2000 && cd .. && rm -rf many && test ! -e many",
		"mv-cp": `mkdir -p src/x/y && echo hi > src/x/y/f && ln -s y/f src/x/l && mv src moved && mv moved/x top
			test "$(cat top/l)" = hi && test "$(readlink top/l)" = y/f
			cp -a top copy 2> err && test ! -s err && test "$(cat copy/l)" = hi && ls -la copy >/dev/null 2>>err && test ! -s err
			printf '#!/bin/sh\necho ran\n' > run.sh && ! ./run.sh 2>/dev/null && chmod +x run.sh && test "$(./run.sh)" = ran
			ln run.sh hard && test "$(stat -c %h run.sh)" = 2
			echo x > locked && chmod 000 locked && test "$(stat -c %a locked)" = 0`,
		"git": `mkdir repo && cd repo && git init -q . && git config user.email a@b.c && git config user.name t
			for i in $(seq 1 200); do echo "file $i" > f$i; done
			git add . && git commit -qm one && test -z "$(git status --porcelain)"
			echo more >> f1 && git commit -qam two && git fsck --full 2>&1 && git gc -q && test $(git log --oneline | wc -l) = 2
			cd .. && git clone -q repo clone && test "$(cat clone/f200)" = "file 200"`,
		"sqlite": `for mode in delete wal; do
			test "$(sqlite3 $mode.db "pragma journal_mode=$mode")" = $mode
			sqlite3 $mode.db 'create table t(x); with recursive c(i) as (select 1 union all select i+1 from c where i<10000) insert into t select i from c'
			test "$(sqlite3 $mode.db 'select sum(x) from t')" = 50005000
			test "$(sqlite3 $mode.db 'pragma mmap_size=1000000; pragma integrity_check' | tail -1)" = ok
			done`,
		"rg": "mkdir s && echo needle > s/a && echo hay > s/b && test \"$(rg -l needle s)\" = s/a && test \"$(rg --mmap -l needle s)\" = s/a",
		"flock": `: > lock
			flock lock sleep 2 & sleep 0.3
			! flock -n lock true
			! flock -n -s lock true
			wait && flock -n lock true`,
		"fcntl": `sqlite3 l.db 'create table t(x)'
			(printf 'begin exclusive;\n'; sleep 2; printf 'commit;\n') | sqlite3 l.db & sleep 0.5
			! sqlite3 l.db 'insert into t values(1)' 2>/dev/null
			wait && sqlite3 l.db 'insert into t values(1)'`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := e.p(name)
			must(t, os.Mkdir(dir, 0o755))
			sh(t, dir, script)
		})
	}
}

func TestMmap(t *testing.T) {
	e := setup(t, Options{}, nil)
	cmd := exec.Command(os.Args[0], e.p("m"))
	cmd.Env = append(os.Environ(), "BONITO_FUSE_HELPER=mmap")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	got, err := os.ReadFile(e.b("m"))
	must(t, err)
	if len(got) != 1<<20 || got[0] != 'A' || got[1000] != byte(1000%251) || got[len(got)-1] != 'Z' {
		t.Fatal("mapped writes did not reach the backing file")
	}
}

func TestNotify(t *testing.T) {
	// An hour of cache: only Notify can make a change show.
	e := setup(t, Options{AttrTimeout: time.Hour}, nil)
	eventually := func(what string, ok func() bool) {
		t.Helper()
		for start := time.Now(); !ok(); time.Sleep(time.Millisecond) {
			if time.Since(start) > 500*time.Millisecond {
				t.Fatal("not seen: " + what)
			}
		}
	}
	read := func(name string) string { b, _ := os.ReadFile(e.p(name)); return string(b) }

	if _, err := os.Stat(e.p("f")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	must(t, os.WriteFile(e.b("f"), []byte("first"), 0o644))
	if _, err := os.Stat(e.p("f")); !os.IsNotExist(err) {
		t.Fatalf("absent name was not cached: %v", err)
	}
	e.s.Notify(fsys.Event{Parent: fsys.Root, Name: "f"})
	eventually("new file", func() bool { return read("f") == "first" })

	n := ino(t, e.p("f"))
	held, err := os.Open(e.p("f"))
	must(t, err)
	defer held.Close()
	must(t, os.WriteFile(e.b("f"), []byte("second, longer"), 0o644))
	e.s.Notify(fsys.Event{Ino: n})
	eventually("new content through an open file", func() bool {
		buf := make([]byte, 100)
		m, _ := held.ReadAt(buf, 0)
		return string(buf[:m]) == "second, longer"
	})

	must(t, os.Remove(e.b("f")))
	e.s.Notify(fsys.Event{Parent: fsys.Root, Name: "f"})
	eventually("removal", func() bool { _, err := os.Stat(e.p("f")); return os.IsNotExist(err) })
}

// slow answers EAGAIN for names that start with "slow" until ready is set.
type slow struct {
	fsys.FS
	ready *atomic.Bool
	ino   *atomic.Uint64
}

func (s slow) Lookup(ctx context.Context, dir fsys.Ino, name string) (fsys.Attr, error) {
	if name == "never" {
		return fsys.Attr{}, syscall.EAGAIN
	}
	a, err := s.FS.Lookup(ctx, dir, name)
	if name == "slow" && err == nil {
		s.ino.Store(uint64(a.Ino))
	}
	return a, err
}

func (s slow) Read(ctx context.Context, n fsys.Ino, p []byte, off int64) (int, bool, error) {
	if uint64(n) == s.ino.Load() && !s.ready.Load() {
		return 0, false, syscall.EAGAIN
	}
	return s.FS.Read(ctx, n, p, off)
}

func (s slow) Sync(ctx context.Context, n fsys.Ino) error {
	if a, err := s.FS.Getattr(ctx, n); err == nil && a.Size == 4 {
		return syscall.ENOSPC
	}
	return s.FS.Sync(ctx, n)
}

func TestWaitingAndErrors(t *testing.T) {
	var ready atomic.Bool
	e := setup(t, Options{}, func(f fsys.FS) fsys.FS { return slow{f, &ready, new(atomic.Uint64)} })
	must(t, os.WriteFile(e.b("slow"), []byte("bytes"), 0o644))

	for _, args := range [][]string{{"cat", e.p("slow")}, {"stat", e.p("never")}} {
		cmd := exec.Command(args[0], args[1])
		must(t, cmd.Start())
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			t.Fatalf("%v did not wait: %v", args, err)
		case <-time.After(500 * time.Millisecond):
		}
		start := time.Now()
		must(t, cmd.Process.Signal(os.Interrupt))
		select {
		case <-done:
			t.Logf("%s ended %v after SIGINT", args[0], time.Since(start))
		case <-time.After(3 * time.Second):
			t.Fatalf("%v ignores SIGINT", args)
		}
	}

	time.AfterFunc(300*time.Millisecond, func() { ready.Store(true) })
	start := time.Now()
	want(t, e.p("slow"), "bytes")
	if time.Since(start) < 200*time.Millisecond {
		t.Fatal("read did not wait for the bytes")
	}

	f, err := os.Create(e.p("full"))
	must(t, err)
	_, err = f.WriteString("four")
	must(t, err)
	if err := f.Sync(); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("fsync: %v", err)
	}
	if err := f.Close(); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("close: %v", err)
	}
}

func TestReadOnly(t *testing.T) {
	e := setup(t, Options{ReadOnly: true}, nil)
	must(t, os.WriteFile(e.b("f"), []byte("x"), 0o644))
	want(t, e.p("f"), "x")
	if err := os.WriteFile(e.p("g"), nil, 0o644); !errors.Is(err, syscall.EROFS) {
		t.Fatal(err)
	}
}

// device names the mount of ours in dir.
func device(dir string) string {
	if p, _, _ := points.On(dir); p.Ours {
		return p.ID
	}
	return ""
}

func TestUnmountBusy(t *testing.T) {
	needMount(t)
	lfs, err := localdir.New(t.TempDir())
	must(t, err)
	dir := filepath.Join(t.TempDir(), "with space")
	must(t, os.Mkdir(dir, 0o755))
	opt := Options{FS: lfs, UID: uint32(os.Getuid()), GID: uint32(os.Getgid())}
	s, err := Mount(opt, dir)
	must(t, err)
	if device(dir) == "" {
		t.Fatal("not mounted")
	}
	if _, err := Mount(opt, dir); err == nil {
		t.Fatal("mounted twice")
	}
	f, err := os.Create(filepath.Join(dir, "f"))
	must(t, err)
	ctx := context.Background()
	if err := s.Unmount(ctx, false); !errors.Is(err, syscall.EBUSY) {
		t.Fatalf("busy unmount: %v", err)
	}
	must(t, s.Unmount(ctx, true))
	if device(dir) != "" {
		t.Fatal("still mounted")
	}
	f.Close()
	s.Wait()
	must(t, s.Unmount(ctx, false))
}

func helper(t *testing.T, as *syscall.Credential, mode string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), "BONITO_FUSE_HELPER="+mode)
	cmd.Stderr = os.Stderr
	if as != nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: as}
	}
	return cmd
}

func start(t *testing.T, as *syscall.Credential, back, dir string) *exec.Cmd {
	t.Helper()
	cmd := helper(t, as, "serve", back, dir)
	out, err := cmd.StdoutPipe()
	must(t, err)
	must(t, cmd.Start())
	t.Cleanup(func() { cmd.Process.Kill() })
	if line, err := bufio.NewReader(out).ReadString('\n'); line != "ready\n" {
		t.Fatalf("server: %q %v", line, err)
	}
	return cmd
}

func TestKilledServer(t *testing.T) {
	needMount(t)
	back, dir := t.TempDir(), t.TempDir()
	cmd := start(t, nil, back, dir)
	must(t, os.WriteFile(filepath.Join(dir, "f"), []byte("x"), 0o644))
	must(t, cmd.Process.Kill())
	cmd.Wait()
	var st syscall.Stat_t
	if err := syscall.Stat(dir, &st); !errors.Is(err, syscall.ENOTCONN) {
		t.Fatalf("stat of dead mount: %v", err)
	}
	if device(dir) == "" {
		t.Fatal("not mounted")
	}
	lfs, err := localdir.New(back)
	must(t, err)
	if _, err := Mount(Options{FS: lfs}, dir); err == nil || !strings.Contains(err.Error(), "unmount it first") {
		t.Fatalf("mount over a dead one: %v", err)
	}
	must(t, Unmount(context.Background(), device(dir), true))
	if device(dir) != "" {
		t.Fatal("still mounted")
	}
	must(t, syscall.Stat(dir, &st))
}

func TestNormalUser(t *testing.T) {
	needMount(t)
	if os.Getuid() != 0 {
		t.Skip("needs root to switch to another user")
	}
	base, err := os.MkdirTemp("", "user")
	must(t, err)
	t.Cleanup(func() { os.RemoveAll(base) })
	sh(t, base, "mkdir back mnt && chown -R 1000:1000 . && chmod 755 .")
	as := &syscall.Credential{Uid: 1000, Gid: 1000}
	back, dir := filepath.Join(base, "back"), filepath.Join(base, "mnt")
	asUser := func(script string) *exec.Cmd {
		cmd := exec.Command("sh", "-ec", script)
		cmd.Dir = base
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: as}
		return cmd
	}
	run := func(script string) {
		t.Helper()
		if out, err := asUser(script).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}

	server := start(t, as, back, dir)
	run("echo hi > mnt/f && test $(cat back/f) = hi && grep -q 'fuse.bonito.*user_id=1000' /proc/self/mountinfo")
	holder := asUser("exec sleep 30 < mnt/f")
	must(t, holder.Start())
	time.Sleep(200 * time.Millisecond)
	var exit *exec.ExitError
	if err := helper(t, as, "unmount", dir, "").Run(); !errors.As(err, &exit) || exit.ExitCode() != 3 {
		t.Fatalf("busy unmount by a user: %v", err)
	}
	holder.Process.Kill()
	holder.Wait()
	must(t, helper(t, as, "unmount", dir, "").Run())
	must(t, server.Wait())

	server = start(t, as, back, dir)
	must(t, server.Process.Kill())
	server.Wait()
	must(t, helper(t, as, "unmount", dir, "force").Run())
	if device(dir) != "" {
		t.Fatal("still mounted")
	}

	cmd := helper(t, as, "serve", back, dir)
	cmd.Env = append(cmd.Env, "PATH=/nonexistent")
	var msg strings.Builder
	cmd.Stderr = &msg
	if err := cmd.Run(); err == nil || !strings.Contains(msg.String(), "Install the fuse3 package") {
		t.Fatalf("without fusermount3: %v %q", err, msg.String())
	}
}

func TestMeasure(t *testing.T) {
	needMount(t)
	back, dir := t.TempDir(), t.TempDir()
	sh(t, back, "for d in $(seq 1 100); do mkdir -p tree/$d; (cd tree/$d && seq 1 100 | xargs touch); done")
	server := start(t, nil, back, dir)
	defer func() { Unmount(context.Background(), device(dir), true); server.Wait() }()
	timed := func(what string, fn func()) time.Duration {
		start := time.Now()
		fn()
		d := time.Since(start)
		t.Logf("MEASURE %s: %v", what, d.Round(time.Millisecond))
		return d
	}
	const mib = 256
	for _, bs := range []string{"1M", "4k"} {
		count := map[string]int{"1M": mib, "4k": mib * 256}[bs]
		d := timed("write 256 MiB, bs="+bs, func() {
			sh(t, dir, fmt.Sprintf("dd if=/dev/zero of=seq bs=%s count=%d conv=fsync status=none", bs, count))
		})
		t.Logf("MEASURE write bs=%s: %.0f MB/s", bs, mib*1.048576/d.Seconds())
	}
	for _, pass := range []string{"cold", "cached"} {
		d := timed("read 256 MiB "+pass, func() { sh(t, dir, "dd if=seq of=/dev/null bs=1M status=none") })
		t.Logf("MEASURE read %s: %.0f MB/s", pass, mib*1.048576/d.Seconds())
	}
	timed("1000 small files", func() {
		sh(t, dir, "mkdir small && cd small && for i in $(seq 1 1000); do echo $i > $i; done")
	})
	for _, pass := range []string{"cold", "again"} {
		timed("find 10000 files "+pass, func() { sh(t, dir, "test $(find tree -type f | wc -l) = 10000") })
	}
}
