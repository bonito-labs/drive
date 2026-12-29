package nfs

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/mount/fsys"
	"github.com/bonito-labs/drive/internal/mount/localdir"
	"github.com/bonito-labs/drive/internal/mount/points"
)

type mnt struct {
	t         *testing.T
	s         *Server
	dir, back string // the mount and the folder behind it
	mu        sync.Mutex
	log       bytes.Buffer
}

// newMount mounts a localdir under TMPDIR. A separate process force-unmounts and
// kills this one if it is still there after watchdog seconds.
func newMount(t *testing.T) *mnt { return newMountOf(t, nil) }

func newMountOf(t *testing.T, wrap func(fsys.FS) fsys.FS) *mnt {
	if os.Getenv("BONITO_TEST_MOUNT") != "1" {
		t.Skip("set BONITO_TEST_MOUNT=1 to mount for real")
	}
	base, err := os.MkdirTemp("", "bonito-nfs-")
	if err != nil {
		t.Fatal(err)
	}
	base, err = filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	m := &mnt{t: t, dir: filepath.Join(base, "mnt"), back: filepath.Join(base, "back")}
	if err := os.Mkdir(m.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	fs, err := localdir.New(m.back)
	if err != nil {
		t.Fatal(err)
	}
	var served fsys.FS = fs
	if wrap != nil {
		served = wrap(fs)
	}
	m.s, err = Serve(Options{FS: served, UID: uint32(os.Getuid()), GID: uint32(os.Getgid()), Name: "Bonito Test", Trace: true,
		Log: func(format string, args ...any) {
			m.mu.Lock()
			defer m.mu.Unlock()
			fmt.Fprintf(&m.log, format+"\n", args...)
		}})
	if err != nil {
		t.Fatal(err)
	}
	dog := exec.Command("/bin/sh", "-c", `sleep 115; /sbin/umount -f "$1"; kill -9 "$2"`, "sh", m.dir, strconv.Itoa(os.Getpid()))
	dog.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := dog.Start(); err != nil {
		t.Fatal(err)
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		if _, ok := <-sig; ok {
			Unmount(context.Background(), m.s.Source(), true)
			os.Exit(1)
		}
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := Unmount(ctx, m.s.Source(), false); err != nil {
			t.Log("unmount:", err)
			if err := Unmount(ctx, m.s.Source(), true); err != nil {
				t.Error("forced unmount:", err)
			}
		}
		if _, on, err := points.On(m.dir); on || err != nil {
			t.Error("still mounted:", m.dir, err)
			return // the watchdog stays
		}
		signal.Stop(sig)
		close(sig)
		syscall.Kill(-dog.Process.Pid, syscall.SIGKILL)
		dog.Wait()
		m.s.Close()
		fs.Close()
		os.RemoveAll(base)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := m.s.Mount(ctx, m.dir); err != nil {
		t.Fatal(err)
	}
	return m
}

// sh runs a script with M (the mount) and B (the folder behind it) set. The
// whole process group is killed after the limit.
func (m *mnt) run(limit time.Duration, script string) (string, error) {
	cmd := exec.Command("/bin/bash", "-c", "set -e -o pipefail\n"+script)
	cmd.Env = append(os.Environ(), "M="+m.dir, "B="+m.back)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return "", err
	}
	t := time.AfterFunc(limit, func() { syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	defer t.Stop()
	err := cmd.Wait()
	return out.String(), err
}

func (m *mnt) sh(script string) string {
	m.t.Helper()
	out, err := m.run(60*time.Second, script)
	if err != nil {
		m.t.Fatalf("%s\n%v\n%s", script, err, out)
	}
	return strings.TrimSpace(out)
}

// trace returns the calls logged since the last trace.
func (m *mnt) trace() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := m.log.String()
	m.log.Reset()
	return out
}

func TestMountFiles(t *testing.T) {
	m := newMount(t)
	steps := []struct{ name, script string }{
		{"100MB write and read", `
			dd if=/dev/urandom of="$B/../big" bs=1m count=100 2>/dev/null
			cp "$B/../big" "$M/big"
			cmp "$B/../big" "$B/big"
			cp "$B/../big" "$B/other"
			test "$(shasum < "$M/other")" = "$(shasum < "$B/../big")"
			cmp "$M/big" "$B/../big"
			rm "$M/big" "$M/other"`},
		{"append, truncate, rename over", `
			cd "$B/.."
			echo one > "$M/a"; echo two >> "$M/a"
			test "$(cat "$B/a")" = $'one\ntwo'
			python3 -c 'import os; os.truncate(os.environ["M"]+"/a", 3)'
			test "$(cat "$B/a")" = one
			echo new > "$M/b"; mv "$M/b" "$M/a"
			test "$(cat "$M/a")" = new; test ! -e "$B/b"`},
		{"folders", `
			mkdir -p "$M/d/e"; echo x > "$M/d/e/f"
			mv "$M/d" "$M/d2"; test "$(cat "$B/d2/e/f")" = x
			mkdir "$M/g"; mv "$M/d2/e" "$M/g/"; test "$(cat "$M/g/e/f")" = x
			chmod 750 "$M/g/e"; touch -t 202001020304 "$M/g/e/f"
			cp -Rp "$M/g" "$M/h"
			test "$(stat -f '%Lp' "$B/h/e")" = 750
			test "$(stat -f '%m' "$B/h/e/f")" = "$(stat -f '%m' "$B/g/e/f")"`},
		{"exec, symlink, hard link", `
			printf '#!/bin/sh\necho ran\n' > "$M/s.sh"; chmod +x "$M/s.sh"
			test "$("$M/s.sh")" = ran
			ln -s s.sh "$M/ln"; test "$(readlink "$B/ln")" = s.sh; test "$("$M/ln")" = ran
			ln "$M/s.sh" "$M/hard"; test "$(stat -f %l "$M/hard")" = 2`},
		{"rm -rf of 2000 files", `
			mkdir "$B/many"; (cd "$B/many" && seq 2000 | xargs touch)
			test "$(ls "$M/many" | wc -l)" -eq 2000
			rm -rf "$M/many"; test ! -e "$B/many"
			mkdir "$M/many2"; (cd "$M/many2" && seq 2000 | xargs touch)
			rm -rf "$M/many2"; test ! -e "$B/many2"`},
		{"git", `
			export HOME="$B/.." GIT_CONFIG_NOSYSTEM=1
			mkdir "$M/repo"; cd "$B/.."
			git -C "$M/repo" init -q
			for i in $(seq 200); do echo "file $i" > "$M/repo/f$i"; done
			git -C "$M/repo" add .
			git -C "$M/repo" -c user.name=t -c user.email=t@example.invalid commit -qm one
			# NFS has no extended attributes, so macOS keeps them in "._" files,
			# inside .git too, where git takes them for refs and objects.
			find "$M/repo/.git" -name '._*' -delete
			git -C "$M/repo" fsck --full 2>&1
			test -z "$(git -C "$B/repo" status --porcelain)"
			git -C "$M/repo" gc -q`},
		{"flock and fcntl between processes", `python3 - <<'PY'
import os, fcntl, subprocess, sys
p = os.environ["M"] + "/lock"
f = open(p, "w")
child = "import fcntl,sys\nf=open(sys.argv[1],'r+')\ntry:\n fcntl.%s(f, fcntl.LOCK_EX|fcntl.LOCK_NB)\nexcept OSError:\n sys.exit(3)\n"
for kind in ("flock", "lockf"):
    getattr(fcntl, kind)(f, fcntl.LOCK_EX)
    assert subprocess.call([sys.executable, "-c", child % kind, p]) == 3, kind + " not held"
    getattr(fcntl, kind)(f, fcntl.LOCK_UN)
    assert subprocess.call([sys.executable, "-c", child % kind, p]) == 0, kind + " not freed"
PY`},
		{"sqlite", `
			sqlite3 "$M/db" 'create table t(x); insert into t values (1),(2),(3);'
			test "$(sqlite3 "$M/db" 'select sum(x) from t')" = 6
			sqlite3 "$M/db" 'pragma journal_mode=wal; insert into t values (4);' >/dev/null
			test "$(sqlite3 "$M/db" 'select sum(x) from t; pragma integrity_check')" = $'10\nok'`},
		{"names", `python3 - <<'PY'
import os, unicodedata
M, B = os.environ["M"], os.environ["B"]
long = "n" * 255
open(M + "/" + long, "w").write("long")
assert open(B + "/" + long).read() == "long"
try:
    open(M + "/" + long + "n", "w"); raise SystemExit("256 bytes accepted")
except OSError:
    pass
for form, other, stem in (("NFD", "NFC", "dé"), ("NFC", "NFD", "cé")):
    name, alias = unicodedata.normalize(form, stem), unicodedata.normalize(other, stem)
    open(M + "/" + name, "w").write(form)
    assert open(M + "/" + alias).read() == form, form + " not found as " + other
    assert [n for n in os.listdir(M) if unicodedata.normalize("NFC", n) == stem].__len__() == 1
    os.remove(M + "/" + alias)
    assert not os.path.exists(B + "/" + name)
name = unicodedata.normalize("NFD", "outé")
open(B + "/" + name, "w").write("out")
for n in (name, unicodedata.normalize("NFC", name), [n for n in os.listdir(M) if n.startswith("out")][0]):
    assert open(M + "/" + n).read() == "out", ascii(n)
PY`},
	}
	for _, step := range steps {
		begin := time.Now()
		out, err := m.run(80*time.Second, step.script)
		if err != nil {
			t.Errorf("%s: %v\n%s", step.name, err, out)
		} else {
			t.Logf("%s: ok in %v", step.name, time.Since(begin).Round(time.Millisecond))
		}
		m.trace()
	}
}

// Changes made in the backing folder must be seen through the mount.
func TestMountFreshness(t *testing.T) {
	m := newMount(t)
	out := m.sh(`python3 - <<'PY'
import os, time, random
M, B = os.environ["M"], os.environ["B"]
def until(f):
    t = time.time()
    while not f():
        assert time.time() - t < 3, "stale for 3 s"
        time.sleep(0.005)
    return time.time() - t
def read(n):
    try:
        with open(M+"/"+n, "rb") as f: return f.read()
    except OSError: return None
res = {k: [] for k in ("append", "same size", "new, by name", "new, by listing", "gone, by name", "gone, by listing")}
for i in range(6):
    n, nn, ln = "c%d" % i, "n%d" % i, "l%d" % i
    open(B+"/"+n, "w").write("one\n"); assert read(n) == b"one\n"; time.sleep(random.random()); read(n)
    open(B+"/"+n, "a").write("two\n"); res["append"].append(until(lambda: read(n) == b"one\ntwo\n"))
    time.sleep(random.random())
    open(B+"/"+n, "w").write("ONE\nTWO\n"); res["same size"].append(until(lambda: read(n) == b"ONE\nTWO\n"))
    assert not os.path.exists(M+"/"+nn)
    open(B+"/"+nn, "w").write("x"); res["new, by name"].append(until(lambda: os.path.exists(M+"/"+nn)))
    os.listdir(M); time.sleep(random.random()); os.listdir(M)
    open(B+"/"+ln, "w").write("x"); res["new, by listing"].append(until(lambda: ln in os.listdir(M)))
    os.unlink(B+"/"+nn); res["gone, by name"].append(until(lambda: not os.path.exists(M+"/"+nn)))
    os.listdir(M); os.unlink(B+"/"+ln); res["gone, by listing"].append(until(lambda: ln not in os.listdir(M)))
for k, v in res.items():
    print("%-17s avg %.3f max %.3f s" % (k, sum(v)/len(v), max(v)))
PY`)
	t.Log("\n" + out)
}

func TestMountDeadServer(t *testing.T) {
	m := newMount(t)
	m.sh(`echo data > "$B/f"; ls "$M" >/dev/null`)
	m.s.Close()
	begin := time.Now()
	out, err := m.run(30*time.Second, `cat "$M/f"`)
	took := time.Since(begin)
	t.Log(out, err, took)
	if err == nil || took > 20*time.Second {
		t.Fatal("a dead server must give an error within 20 s")
	}
}

func TestMountSpeed(t *testing.T) {
	m := newMount(t)
	out := m.sh(`python3 - <<'PY'
import os, time, subprocess
M, B = os.environ["M"], os.environ["B"]
MB, size = 1 << 20, 400
block = os.urandom(MB)
def seq_write(path):
    t = time.time()
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o644)
    for i in range(size): os.write(fd, block)
    os.fsync(fd); os.close(fd)
    return size / (time.time() - t)
def seq_read(path):
    t, n = time.time(), 0
    with open(path, "rb", buffering=0) as f:
        while True:
            c = f.read(MB)
            if not c: break
            n += len(c)
    assert n == size * MB
    return size / (time.time() - t)
seq_write(B + "/r")
print("sequential write %6.0f MB/s (same disk, no mount: %.0f)" % (seq_write(M + "/w"), seq_write(B + "/w2")))
print("sequential read  %6.0f MB/s, not cached by the client" % seq_read(M + "/r"))
print("sequential read  %6.0f MB/s, cached" % seq_read(M + "/r"))
for p in ("w", "w2", "r"): os.remove(B + "/" + p)
open(B + "/one", "w").close()
def stats(pause, n):
    total = 0
    for i in range(n):
        time.sleep(pause)
        t = time.perf_counter(); os.stat(M + "/one"); total += time.perf_counter() - t
    return total / n * 1e6
print("stat, cached        %6.1f us" % stats(0, 2000))
print("stat, after 1.1 s   %6.0f us" % stats(1.1, 5))
os.mkdir(M + "/small")
t = time.time()
for i in range(1000):
    with open(M + "/small/%d" % i, "wb") as f: f.write(b"x" * 100)
t = time.time() - t
print("create+write+close  %6.2f s for 1000 files (%.1f ms each)" % (t, t))
for d in range(100):
    os.mkdir(B + "/tree%d" % d)
    for i in range(100): open(B + "/tree%d/%d" % (d, i), "w").close()
for label in ("first", "again"):
    t = time.time()
    n = int(subprocess.check_output("find '%s'/tree* -type f | wc -l" % M, shell=True))
    assert n == 10000, n
    print("find 10000 files    %6.2f s (%s)" % (time.time() - t, label))
PY`)
	t.Log("\n" + out)
}
