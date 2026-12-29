//go:build unix

package apps

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/text/unicode/norm"
)

func quick(name string, work func(*C)) *check {
	return &check{name: name, limit: time.Minute, work: work}
}

func (c *C) open(rel string, flag int) *os.File {
	f, err := os.OpenFile(c.Path(rel), flag, 0o644)
	c.Must(err)
	return f
}

func (c *C) writeAt(f *os.File, data []byte, off int64) {
	_, err := f.WriteAt(data, off)
	c.Must(err)
}

func (c *C) write(f *os.File, data []byte) {
	_, err := f.Write(data)
	c.Must(err)
}

func (c *C) rename(from, to string) { c.Must(os.Rename(c.Path(from), c.Path(to))) }

func (c *C) remove(rel string) { c.Must(os.Remove(c.Path(rel))) }

func (c *C) mkdir(rel string) { c.Must(os.MkdirAll(c.Path(rel), 0o755)) }

func fileChecks() []*check {
	return []*check{
		quick("create", func(c *C) {
			big := random(3<<20 + 17)
			c.Write("empty", nil)
			c.Write("small", []byte("hello\n"))
			c.Write("big", big)
			c.WantFile("empty", nil)
			c.WantFile("small", []byte("hello\n"))
			c.WantFile("big", big)
			c.WantNames("", "big", "empty", "small")
		}),
		quick("exclusive-create", func(c *C) {
			c.Write("taken", []byte("first"))
			if f, err := os.OpenFile(c.Path("taken"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644); !errors.Is(err, fs.ErrExist) {
				c.Fatalf("O_EXCL on a taken name: got %v (file %v), want file exists", err, f != nil)
			}
			c.WantFile("taken", []byte("first"))
			for round := range 20 {
				name := c.Path("race" + strconv.Itoa(round))
				var won atomic.Int32
				var wg sync.WaitGroup
				for range 6 {
					wg.Go(func() {
						f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
						if err == nil {
							won.Add(1)
							f.Close()
						} else if !errors.Is(err, fs.ErrExist) {
							c.Errorf("O_EXCL race: %v", err)
						}
					})
				}
				wg.Wait()
				if won.Load() != 1 {
					c.Fatalf("%d of 6 exclusive creates of one name succeeded", won.Load())
				}
			}
		}),
		quick("append", func(c *C) {
			var all []byte
			for i := range 50 {
				line := fmt.Appendf(nil, "line %d\n", i)
				f := c.open("log", os.O_WRONLY|os.O_APPEND|os.O_CREATE)
				c.write(f, line)
				c.Must(f.Close())
				all = append(all, line...)
			}
			a := c.open("log", os.O_WRONLY|os.O_APPEND)
			b := c.open("log", os.O_WRONLY|os.O_APPEND)
			c.write(a, []byte("from a\n"))
			c.write(b, []byte("from b\n"))
			c.Must(a.Close())
			c.Must(b.Close())
			c.WantFile("log", append(all, "from a\nfrom b\n"...))
		}),
		quick("truncate", func(c *C) {
			data := random(200_000)
			c.Write("down", data)
			c.Must(os.Truncate(c.Path("down"), 1000))
			c.WantFile("down", data[:1000])
			c.Write("up", data[:10])
			c.Must(os.Truncate(c.Path("up"), 70_000))
			c.WantFile("up", append(slices.Clone(data[:10]), make([]byte, 69_990)...))
			// Cut and grow again must not bring the old bytes back.
			c.Write("again", data)
			f := c.open("again", os.O_RDWR)
			c.Must(f.Truncate(5))
			c.Must(f.Truncate(100))
			c.Must(f.Close())
			c.WantFile("again", append(slices.Clone(data[:5]), make([]byte, 95)...))
		}),
		quick("sparse-write", func(c *C) {
			f := c.open("sparse", os.O_WRONLY|os.O_CREATE)
			c.writeAt(f, []byte("end"), 1<<20)
			c.writeAt(f, []byte("begin"), 0)
			c.Must(f.Close())
			want := make([]byte, 1<<20+3)
			copy(want, "begin")
			copy(want[1<<20:], "end")
			c.WantFile("sparse", want)
		}),
		quick("pwrite-out-of-order", func(c *C) {
			const block, n = 32 << 10, 64
			data := random(block * n)
			f := c.open("f", os.O_WRONLY|os.O_CREATE)
			for i := range n {
				k := (i*37 + 11) % n
				c.writeAt(f, data[k*block:(k+1)*block], int64(k*block))
			}
			c.Must(f.Close())
			c.WantFile("f", data)
		}),
		quick("overwrite-in-place", func(c *C) {
			data := random(1 << 20)
			c.Write("f", data)
			before, err := os.Stat(c.Path("f"))
			c.Must(err)
			f := c.open("f", os.O_RDWR)
			for _, off := range []int{0, 4095, 65536, 500_001, len(data) - 7} {
				c.writeAt(f, []byte("CHANGED"), int64(off))
				copy(data[off:], "CHANGED")
			}
			got := make([]byte, 7)
			_, err = f.ReadAt(got, 4095)
			c.Must(err)
			if string(got) != "CHANGED" {
				c.Fatalf("the writing handle reads back %q", got)
			}
			c.Must(f.Close())
			after, err := os.Stat(c.Path("f"))
			c.Must(err)
			if !os.SameFile(before, after) {
				c.Errorf("writing in place gave the file another inode number")
			}
			c.WantFile("f", data)
		}),
		quick("mmap", func(c *C) {
			data := random(256 << 10)
			c.Write("f", data)
			f := c.open("f", os.O_RDWR)
			defer f.Close()
			m, err := syscall.Mmap(int(f.Fd()), 0, len(data), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
			if err != nil {
				c.Fatalf("mmap: %v", err)
			}
			if !bytes.Equal(m, data) {
				c.Fatalf("the mapped file does not hold what was written")
			}
			for _, off := range []int{0, 100_000, len(data) - 5} {
				copy(m[off:], "MMAP!")
				copy(data[off:], "MMAP!")
			}
			if err := msync(m); err != nil {
				c.Fatalf("msync: %v", err)
			}
			c.Must(syscall.Munmap(m))
			c.Must(f.Close())
			c.WantFile("f", data)
		}),
		quick("rename-over-open", func(c *C) {
			old, new := random(100_000), random(50_000)
			c.Write("f", old)
			c.Write("g", new)
			f := c.open("f", os.O_RDONLY)
			defer f.Close()
			c.rename("g", "f")
			got, err := io.ReadAll(f)
			if err != nil || !bytes.Equal(got, old) {
				c.Fatalf("the handle opened before the rename reads %s (%v), want the old content", describe(got), err)
			}
			c.Must(f.Close())
			c.WantFile("f", new)
			c.WantAbsent("g")
		}),
		quick("unlink-open", func(c *C) {
			data := random(100_000)
			c.Write("f", data)
			f := c.open("f", os.O_RDWR)
			defer f.Close()
			c.remove("f")
			if _, err := os.Lstat(c.Path("f")); !errors.Is(err, fs.ErrNotExist) {
				c.Fatalf("the removed name is still there: %v", err)
			}
			c.writeAt(f, []byte("after unlink"), 10)
			copy(data[10:], "after unlink")
			got := make([]byte, len(data))
			if _, err := f.ReadAt(got, 0); err != nil || !bytes.Equal(got, data) {
				c.Fatalf("the open handle of a removed file reads %s (%v)", describe(got), err)
			}
			c.Must(f.Close())
			// A network file system may take a moment to drop its stand-in.
			deadline := time.Now().Add(5 * time.Second)
			for len(c.names(c.Root)) > 0 && time.Now().Before(deadline) {
				time.Sleep(50 * time.Millisecond)
			}
			c.WantNames("")
		}),
		quick("fsync", func(c *C) {
			c.mkdir("d")
			data := random(1 << 20)
			f := c.open("d/f", os.O_WRONLY|os.O_CREATE)
			c.write(f, data)
			if err := f.Sync(); err != nil {
				c.Fatalf("fsync of a file: %v", err)
			}
			c.Must(f.Close())
			for _, dir := range []string{"d", ""} {
				d, err := os.Open(c.Path(dir))
				c.Must(err)
				if err := d.Sync(); err != nil {
					c.Errorf("fsync of a folder: %v", err)
				}
				c.Must(d.Close())
			}
			c.WantFile("d/f", data)
		}),
		quick("chmod-exec", func(c *C) {
			script := []byte("#!/bin/sh\necho ran\n")
			c.Write("s.sh", script)
			c.Must(os.Chmod(c.Path("s.sh"), 0o755))
			if out := c.Cmd(c.Path("s.sh")); out != "ran\n" {
				c.Fatalf("the script printed %q", out)
			}
			c.Write("ro", []byte("x"))
			c.Must(os.Chmod(c.Path("ro"), 0o400))
			c.WantFile("s.sh", script)
			c.WantMode("s.sh", 0o755)
			c.WantFile("ro", []byte("x"))
			c.WantMode("ro", 0o400)
		}),
		quick("mtime", func(c *C) {
			when := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
			c.Write("f", []byte("x"))
			c.Must(os.Chtimes(c.Path("f"), when, when))
			c.WantFile("f", []byte("x"))
			c.WantTime("f", when)
			c.Write("moved-from", []byte("y"))
			c.Must(os.Chtimes(c.Path("moved-from"), when, when))
			c.rename("moved-from", "moved-to")
			c.WantFile("moved-to", []byte("y"))
			c.WantTime("moved-to", when)
			c.Write("g", []byte("1"))
			c.Must(os.Chtimes(c.Path("g"), when, when))
			c.Write("g", []byte("2"))
			info, err := os.Stat(c.Path("g"))
			c.Must(err)
			if time.Since(info.ModTime()).Abs() > 5*time.Minute {
				c.Fatalf("writing did not move the modification time on: %s", info.ModTime())
			}
		}),
		quick("long-names", func(c *C) {
			names := []string{strings.Repeat("a", 255), strings.Repeat("界", 85), strings.Repeat("d", 200) + ".txt"}
			for _, n := range names {
				c.Write(n, []byte(n))
				c.WantFile(n, []byte(n))
			}
			err := os.WriteFile(c.Path(strings.Repeat("b", 256)), nil, 0o644)
			if err == nil {
				c.Notef("a name of 256 bytes is accepted")
				c.remove(strings.Repeat("b", 256))
			} else if errno(err) != syscall.ENAMETOOLONG {
				c.Errorf("a name of 256 bytes: %s, want file name too long", c.short(err.Error()))
			}
			c.WantNames("", slices.Clone(names)...)
		}),
		quick("unicode-names", func(c *C) {
			composed := norm.NFC.String("café résumé")
			decomposed := norm.NFD.String("über naïve")
			plain := []string{composed, decomposed, "日本語.txt", "emoji \U0001F600", " spaces  inside ", "-dash", "quote'\"", "back\\slash", "new\nline"}
			for _, n := range plain {
				c.Write(n, []byte("content of "+n))
				c.WantFile(n, []byte("content of "+n))
			}
			// The other spelling of a name is that file or no file, never
			// another one.
			for name, other := range map[string]string{composed: norm.NFD.String(composed), decomposed: norm.NFC.String(decomposed)} {
				got, err := os.ReadFile(c.Path(other))
				switch {
				case errors.Is(err, fs.ErrNotExist):
					c.Notef("NFC and NFD spellings are different names here")
				case err != nil:
					c.Errorf("reading %+q by its other spelling: %v", name, c.short(err.Error()))
				case string(got) != "content of "+name:
					c.Errorf("the other spelling of %+q reads %s", name, describe(got))
				}
			}
			c.WantNames("", slices.Clone(plain)...)
		}),
		quick("case-rename", func(c *C) {
			c.Write("Name.txt", []byte("same file"))
			c.rename("Name.txt", "name.txt")
			c.WantNames("", "name.txt")
			c.WantFile("name.txt", []byte("same file"))
			c.mkdir("Folder")
			c.Write("Folder/inside", []byte("in"))
			c.rename("Folder", "folder")
			c.WantNames("", "folder", "name.txt")
			c.WantFile("folder/inside", []byte("in"))
			if _, err := os.Lstat(c.Path("NAME.TXT")); err == nil {
				c.Notef("names differing only in case are one file here")
			} else {
				c.Notef("names are case-sensitive here")
			}
		}),
		{name: "big-folder", limit: 5 * time.Minute, work: func(c *C) {
			names := make([]string, 5000)
			for i := range names {
				names[i] = fmt.Sprintf("file-%05d-%s", i, strings.Repeat("x", i%40))
				c.Write(names[i], []byte(strconv.Itoa(i)))
				if i%500 == 0 {
					c.Step("created %d of %d files", i, len(names))
				}
			}
			c.WantNames("", slices.Clone(names)...)
			// A second listing comes from whatever was cached by the first.
			c.WantNames("", slices.Clone(names)...)
			for i := 0; i < len(names); i += 97 {
				c.WantFile(names[i], []byte(strconv.Itoa(i)))
			}
		}},
		{name: "listing-under-change", limit: 3 * time.Minute, work: func(c *C) {
			var stable []string
			for i := range 1000 {
				stable = append(stable, fmt.Sprintf("stable-%04d", i))
				c.Write(stable[i], nil)
			}
			quit := make(chan struct{})
			var wg sync.WaitGroup
			var changes atomic.Int64
			wg.Go(func() {
				for i := 0; ; i++ {
					select {
					case <-quit:
						return
					default:
					}
					name := c.Path(fmt.Sprintf("churn-%05d", i))
					if err := os.WriteFile(name, nil, 0o644); err != nil {
						c.Errorf("create while listing: %s", c.short(err.Error()))
						return
					}
					if i >= 20 {
						if err := os.Remove(c.Path(fmt.Sprintf("churn-%05d", i-20))); err != nil {
							c.Errorf("remove while listing: %s", c.short(err.Error()))
							return
						}
					}
					changes.Add(1)
				}
			})
			defer func() { close(quit); wg.Wait() }()
			for round := range 20 {
				c.Step("listing %d", round)
				got := c.names(c.Root)
				for _, n := range stable {
					if _, ok := slices.BinarySearch(got, n); !ok {
						c.Fatalf("%s, which was never touched, is missing from listing %d of %d names", n, round, len(got))
					}
				}
			}
			if changes.Load() == 0 {
				c.Errorf("nothing changed while listing")
			}
			close(quit)
			wg.Wait()
			quit = make(chan struct{})
			for _, n := range c.names(c.Root) {
				if strings.HasPrefix(n, "churn-") {
					c.remove(n)
				}
			}
			c.WantNames("", stable...)
		}},
		quick("deep-folders", func(c *C) {
			deep := strings.Repeat("folder-with-a-name/", 40)
			c.mkdir(deep)
			c.Write(deep+"bottom", []byte("deep"))
			c.Same(deep+"bottom", []byte("deep"))
			c.mkdir("moved")
			c.rename("folder-with-a-name", "moved/here")
			c.WantFile("moved/here/"+strings.TrimPrefix(deep, "folder-with-a-name/")+"bottom", []byte("deep"))
			c.WantNames("", "moved")
		}),
		quick("empty-folders", func(c *C) {
			c.mkdir("a/b/c")
			c.mkdir("gone")
			c.remove("gone")
			c.mkdir("full")
			c.Write("full/f", nil)
			if err := syscall.Rmdir(c.Path("full")); err != syscall.ENOTEMPTY {
				c.Errorf("rmdir of a folder that is not empty: %v, want directory not empty", err)
			}
			c.WantNames("", "a", "full")
			c.WantNames("a/b", "c")
			c.WantNames("a/b/c")
		}),
		quick("symlink", func(c *C) {
			c.Write("target", []byte("the target"))
			c.mkdir("d")
			if err := os.Symlink("../target", c.Path("d/link")); err != nil {
				c.Notef("symlinks are refused: %s", c.short(err.Error()))
				c.WantAbsent("d/link")
				return
			}
			c.WantLink("d/link", "../target")
			c.Same("d/link", []byte("the target"))
			c.Must(os.Symlink("no-such-file", c.Path("dangling")))
			c.WantLink("dangling", "no-such-file")
			if _, err := os.ReadFile(c.Path("dangling")); !errors.Is(err, fs.ErrNotExist) {
				c.Errorf("reading a dangling link: %v", err)
			}
			c.rename("target", "renamed")
			if _, err := os.ReadFile(c.Path("d/link")); !errors.Is(err, fs.ErrNotExist) {
				c.Errorf("reading a link after its target moved: %v", err)
			}
			c.Write("target", []byte("another"))
			c.Same("d/link", []byte("another"))
		}),
		quick("hard-link", func(c *C) {
			c.Write("a", []byte("one"))
			if err := os.Link(c.Path("a"), c.Path("b")); err != nil {
				c.Notef("hard links are refused: %s", c.short(err.Error()))
				c.WantAbsent("b")
				c.WantFile("a", []byte("one"))
				return
			}
			f := c.open("b", os.O_WRONLY|os.O_APPEND)
			c.write(f, []byte(" two"))
			c.Must(f.Close())
			c.Same("a", []byte("one two"))
			info, err := os.Stat(c.Path("a"))
			c.Must(err)
			if n := uint64(info.Sys().(*syscall.Stat_t).Nlink); n != 2 {
				c.Errorf("link count is %d, want 2", n)
			}
			c.remove("a")
			c.WantFile("b", []byte("one two"))
			c.WantAbsent("a")
		}),
		quick("flock", func(c *C) { c.locks("flock") }),
		quick("fcntl-lock", func(c *C) { c.locks("fcntl") }),
		quick("offsets-over-4gib", func(c *C) {
			f := c.open("huge", os.O_RDWR|os.O_CREATE)
			defer f.Close()
			parts := []part{{0, []byte("start")}, {4<<30 - 3, []byte("across four GiB")}, {5<<30 + 12345, []byte("beyond five GiB")}}
			for _, p := range parts {
				c.writeAt(f, p.Data, p.Off)
			}
			c.Must(f.Close())
			size := parts[2].Off + int64(len(parts[2].Data))
			// The hole between must read as zeros, not as wrapped offsets.
			c.WantParts("huge", size, append(parts, part{1 << 32 / 2, make([]byte, 4096)}, part{5 << 30, make([]byte, 4096)})...)
		}),
		quick("concurrent-writers", func(c *C) {
			const n = 16
			data := make([][]byte, n)
			var wg sync.WaitGroup
			for i := range n {
				data[i] = random(512 << 10)
				wg.Go(func() {
					f, err := os.Create(c.Path("w" + strconv.Itoa(i)))
					if err != nil {
						c.Errorf("%s", c.short(err.Error()))
						return
					}
					for off := 0; off < len(data[i]); off += 16 << 10 {
						if _, err := f.Write(data[i][off : off+16<<10]); err != nil {
							c.Errorf("%s", c.short(err.Error()))
							break
						}
					}
					if err := f.Close(); err != nil {
						c.Errorf("%s", c.short(err.Error()))
					}
				})
			}
			wg.Wait()
			for i := range n {
				c.WantFile("w"+strconv.Itoa(i), data[i])
			}
		}),
		quick("atomic-replace-readers", func(c *C) {
			const size, rounds = 128 << 10, 150
			version := func(i int) []byte { return bytes.Repeat([]byte{byte(i)}, size) }
			c.Write("f", version(0))
			done := c.Scratch + "/replaced"
			os.Remove(done)
			var readers []*strings.Builder
			var waits []func() error
			for range 3 {
				cmd := c.role("reader", c.Path("f"), strconv.Itoa(size), done)
				out := &strings.Builder{}
				cmd.Stdout = out
				c.Must(cmd.Start())
				readers, waits = append(readers, out), append(waits, cmd.Wait)
			}
			for i := 1; i <= rounds; i++ {
				c.Write(".f.tmp", version(i))
				c.rename(".f.tmp", "f")
			}
			c.Must(os.WriteFile(done, nil, 0o600))
			for i, wait := range waits {
				err := wait()
				out := strings.TrimSpace(readers[i].String())
				if err != nil {
					c.Errorf("a reader during atomic replaces saw: %s", out)
				} else {
					c.Step("reader %d: %s reads", i, out)
				}
			}
			c.WantFile("f", version(rounds))
			c.WantNames("", "f")
		}),
		quick("xattr", func(c *C) {
			if runtime.GOOS != "darwin" {
				c.Skipf("checked with the macOS xattr tool")
			}
			tool := c.Look("xattr")
			c.Write("f", []byte("x"))
			if _, stderr, err := c.Try(tool, "-w", "com.example.tag", "blue", "f"); err != nil {
				c.Notef("extended attributes are refused: %s", strings.TrimSpace(stderr))
				return
			}
			c.rename("f", "g")
			if got := c.Cmd(tool, "-p", "com.example.tag", "g"); got != "blue\n" {
				c.Fatalf("the attribute reads %q after a rename", got)
			}
			if _, err := os.Lstat(c.Path("._g")); err == nil {
				c.Notef("extended attributes are kept in ._ files")
			}
			c.WantFile("g", []byte("x"))
		}),
	}
}

// locks checks that a lock held here is seen by another process.
func (c *C) locks(kind string) {
	c.Write("locked", []byte("x"))
	f := c.open("locked", os.O_RDWR)
	defer f.Close()
	if err := lock(f, kind, true); err != nil {
		if errno(err) == syscall.ENOTSUP || errno(err) == syscall.ENOLCK || errno(err) == syscall.ENOSYS {
			c.Notef("%s locks are refused: %v", kind, err)
			return
		}
		c.Fatalf("%s: %v", kind, err)
	}
	try := func() int {
		out, err := c.role("trylock", c.Path("locked"), kind).Output()
		code := exitCode(err)
		if code != 0 && code != 3 {
			c.Fatalf("the other process: %v %s", err, out)
		}
		return code
	}
	if try() != 3 {
		c.Errorf("another process got the %s lock that this one holds", kind)
	}
	c.Must(lock(f, kind, false))
	if try() != 0 {
		c.Errorf("the %s lock stays held after it was released", kind)
	}
}

// lock takes or releases a whole-file lock without waiting.
func lock(f *os.File, kind string, take bool) error {
	if kind == "flock" {
		how := syscall.LOCK_UN
		if take {
			how = syscall.LOCK_EX | syscall.LOCK_NB
		}
		return syscall.Flock(int(f.Fd()), how)
	}
	l := syscall.Flock_t{Type: syscall.F_UNLCK}
	if take {
		l.Type = syscall.F_WRLCK
	}
	return syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &l)
}

// runRole is the second process of a check.
func runRole(role string, args []string) {
	switch role {
	case "trylock":
		f, err := os.OpenFile(args[0], os.O_RDWR, 0)
		if err == nil {
			err = lock(f, args[1], true)
		}
		switch {
		case err == nil:
		case errno(err) == syscall.EAGAIN || errno(err) == syscall.EACCES:
			os.Exit(3)
		default:
			fmt.Println(err)
			os.Exit(1)
		}
	case "reader":
		size, _ := strconv.Atoi(args[1])
		reads := 0
		for deadline := time.Now().Add(45 * time.Second); time.Now().Before(deadline); reads++ {
			data, err := os.ReadFile(args[0])
			switch {
			case err != nil:
				fmt.Printf("an error after %d reads: %v", reads, err)
				os.Exit(1)
			case len(data) != size:
				fmt.Printf("%d bytes instead of %d after %d reads", len(data), size, reads)
				os.Exit(1)
			case bytes.Count(data, data[:1]) != size:
				fmt.Printf("a mix of versions after %d reads", reads)
				os.Exit(1)
			}
			if _, err := os.Stat(args[2]); err == nil && reads > 0 {
				break
			}
		}
		fmt.Print(reads)
	}
}
