package localdir

import (
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/mount/fsys"
)

// keeping skips where no folder is kept open.
func keeping(t *testing.T) {
	t.Helper()
	if closeBeforeRename {
		t.Skip("an open folder would stop a rename")
	}
}

func opened(f *FS) []*os.Root {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*os.Root
	for _, d := range f.folders {
		out = append(out, d.root)
	}
	return out
}

// tree makes a/b/c/x and reads it once, so that all three folders are open.
func tree(t *testing.T, f *FS) (dirs [3]fsys.Ino, x fsys.Attr) {
	t.Helper()
	at := fsys.Root
	for i, name := range []string{"a", "b", "c"} {
		at = must(f.Mkdir(ctx, at, name, 0o755)).Ino
		dirs[i] = at
	}
	x = file(t, f, at, "x", "old")
	if got := must(f.Lookup(ctx, at, "x")); got.Ino != x.Ino {
		t.Fatal(got)
	}
	want := 3
	if closeBeforeRename {
		want = 0
	}
	if n := len(opened(f)); n != want {
		t.Fatalf("%d folders open, want %d", n, want)
	}
	return dirs, x
}

// walk looks a path up from the root, as a program would.
func walk(f *FS, path ...string) (fsys.Attr, error) {
	a := fsys.Attr{Ino: fsys.Root}
	for _, name := range path {
		var err error
		if a, err = f.Lookup(ctx, a.Ino, name); err != nil {
			return a, err
		}
	}
	return a, nil
}

// The parents are opened once, however many calls there are.
func TestFoldersStayOpen(t *testing.T) {
	keeping(t)
	f, _ := newFS(t)
	dirs, x := tree(t, f)
	before := opened(f)
	for range 100 {
		must(f.Getattr(ctx, x.Ino))
		must(f.Lookup(ctx, dirs[2], "x"))
	}
	for _, root := range opened(f) {
		if !slices.Contains(before, root) {
			t.Fatal("opened again")
		}
	}
}

// Whatever happens to a parent that is held open, the next call sees what is on
// disk. Each case runs with the change made by another program and by this one.
func TestParentChanges(t *testing.T) {
	outside := t.TempDir()
	check(t, os.MkdirAll(filepath.Join(outside, "c"), 0o755))
	check(t, os.WriteFile(filepath.Join(outside, "c", "x"), []byte("secret"), 0o644))

	type env struct {
		f    *FS
		dir  string
		dirs [3]fsys.Ino
	}
	renew := func(t *testing.T, e env) {
		check(t, os.MkdirAll(filepath.Join(e.dir, "a", "b", "c"), 0o755))
		check(t, os.WriteFile(filepath.Join(e.dir, "a", "b", "c", "x"), []byte("newer"), 0o644))
	}
	for name, tt := range map[string]struct {
		theirs, ours func(t *testing.T, e env)
		size         int64 // of a/b/c/x afterwards, -1 when there is none
	}{
		"replaced": {
			theirs: func(t *testing.T, e env) {
				check(t, os.MkdirAll(filepath.Join(e.dir, "n", "c"), 0o755))
				check(t, os.WriteFile(filepath.Join(e.dir, "n", "c", "x"), []byte("newer"), 0o644))
				check(t, os.Rename(filepath.Join(e.dir, "a", "b"), filepath.Join(e.dir, "was")))
				check(t, os.Rename(filepath.Join(e.dir, "n"), filepath.Join(e.dir, "a", "b")))
			},
			ours: func(t *testing.T, e env) {
				n := must(e.f.Mkdir(ctx, fsys.Root, "n", 0o755))
				c := must(e.f.Mkdir(ctx, n.Ino, "c", 0o755))
				file(t, e.f, c.Ino, "x", "newer")
				check(t, e.f.Rename(ctx, e.dirs[0], "b", fsys.Root, "was", false))
				check(t, e.f.Rename(ctx, fsys.Root, "n", e.dirs[0], "b", false))
			},
			size: 5,
		},
		"renamed away": {
			theirs: func(t *testing.T, e env) {
				check(t, os.Rename(filepath.Join(e.dir, "a", "b"), filepath.Join(e.dir, "was")))
			},
			ours: func(t *testing.T, e env) {
				check(t, e.f.Rename(ctx, e.dirs[0], "b", fsys.Root, "was", false))
			},
			size: -1,
		},
		"renamed away and made again": {
			theirs: func(t *testing.T, e env) {
				check(t, os.Rename(filepath.Join(e.dir, "a"), filepath.Join(e.dir, "was")))
				renew(t, e)
			},
			ours: func(t *testing.T, e env) {
				check(t, e.f.Rename(ctx, fsys.Root, "a", fsys.Root, "was", false))
				renew(t, e)
			},
			size: 5,
		},
		"moved out of the root": {
			theirs: func(t *testing.T, e env) {
				check(t, os.Rename(filepath.Join(e.dir, "a", "b"), filepath.Join(filepath.Dir(e.dir), "gone")))
			},
			size: -1,
		},
		"deleted": {
			theirs: func(t *testing.T, e env) { check(t, os.RemoveAll(filepath.Join(e.dir, "a", "b"))) },
			ours: func(t *testing.T, e env) {
				check(t, e.f.Remove(ctx, e.dirs[2], "x"))
				check(t, e.f.Rmdir(ctx, e.dirs[1], "c"))
				check(t, e.f.Rmdir(ctx, e.dirs[0], "b"))
			},
			size: -1,
		},
		"deleted and made again": {
			theirs: func(t *testing.T, e env) {
				check(t, os.RemoveAll(filepath.Join(e.dir, "a")))
				renew(t, e)
			},
			size: 5,
		},
		"turned into a link out": {
			theirs: func(t *testing.T, e env) {
				check(t, os.RemoveAll(filepath.Join(e.dir, "a", "b")))
				if err := os.Symlink(outside, filepath.Join(e.dir, "a", "b")); err != nil {
					t.Skip(err)
				}
			},
			ours: func(t *testing.T, e env) {
				check(t, e.f.Rename(ctx, e.dirs[0], "b", fsys.Root, "was", false))
				if _, err := e.f.Symlink(ctx, e.dirs[0], "b", outside); err != nil {
					t.Skip(err)
				}
			},
			size: -1,
		},
		"turned into a file": {
			theirs: func(t *testing.T, e env) {
				check(t, os.RemoveAll(filepath.Join(e.dir, "a", "b")))
				check(t, os.WriteFile(filepath.Join(e.dir, "a", "b"), []byte("file"), 0o644))
			},
			size: -1,
		},
	} {
		for who, change := range map[string]func(*testing.T, env){"theirs": tt.theirs, "ours": tt.ours} {
			if change == nil {
				continue
			}
			t.Run(name+"/"+who, func(t *testing.T) {
				f, dir := newFS(t)
				dirs, x := tree(t, f)
				// On Windows the open x would keep others from renaming its parents.
				f.mu.Lock()
				f.unlock()
				f.mu.Unlock()
				change(t, env{f, dir, dirs})

				// The old number must not lead into whatever took the place.
				if got, err := f.Getattr(ctx, x.Ino); err == nil && got.Size != 3 {
					t.Fatal("the old file is now", got)
				}
				got, err := walk(f, "a", "b", "c", "x")
				if tt.size < 0 {
					if err == nil {
						t.Fatal("still there:", got)
					}
				} else if check(t, err); got.Size != tt.size || got.Ino == x.Ino || content(t, f, got.Ino) != "newer" {
					t.Fatal("stale:", got)
				}
				// The number of the folder must not lead there either.
				if got, err := f.Lookup(ctx, dirs[1], "c"); err == nil {
					if p := must(f.Path(got.Ino)); !os.SameFile(must(os.Lstat(p)), must(f.root.Lstat(must(filepath.Rel(dir, p))))) {
						t.Fatal("led to", p)
					}
				}
				// What is made in the old folder is where its number leads, or nowhere.
				for i, dir := range dirs {
					name := fmt.Sprint("new", i)
					if a, err := f.Create(ctx, dir, name, 0o644, true); err == nil {
						check(t, f.Write(ctx, a.Ino, []byte(name), 0))
						if s := must(os.ReadFile(must(f.Path(a.Ino)))); string(s) != name {
							t.Fatalf("%s holds %q", name, s)
						}
						check(t, f.Rename(ctx, dir, name, dir, name+"b", false))
						check(t, f.Remove(ctx, dir, name+"b"))
					}
				}
				if s := must(os.ReadFile(filepath.Join(outside, "c", "x"))); string(s) != "secret" {
					t.Fatal("changed outside")
				}
				if n := len(must(os.ReadDir(outside))); n != 1 {
					t.Fatal("made outside")
				}
			})
		}
	}
}

// A folder that may no longer be opened or searched is as closed as before.
func TestParentPermissions(t *testing.T) {
	keeping(t)
	if os.Getuid() == 0 {
		t.Skip("root may do everything")
	}
	for _, mode := range []uint32{0, 0o300, 0o600} {
		for _, who := range []string{"theirs", "ours"} {
			t.Run(fmt.Sprintf("%o/%s", mode, who), func(t *testing.T) {
				f, dir := newFS(t)
				dirs, x := tree(t, f)
				p := filepath.Join(dir, "a", "b")
				t.Cleanup(func() { os.Chmod(p, 0o700) })
				if who == "ours" {
					must(f.Setattr(ctx, dirs[1], fsys.SetAttr{Mode: &mode}))
				} else {
					check(t, os.Chmod(p, fs.FileMode(mode)))
				}
				for range 2 {
					_, err := f.Getattr(ctx, x.Ino)
					want(t, err, syscall.EACCES)
					_, err = f.Lookup(ctx, dirs[2], "x")
					want(t, err, syscall.EACCES)
				}
				check(t, os.Chmod(p, 0o700))
				if got := must(f.Getattr(ctx, x.Ino)); got.Ino != x.Ino {
					t.Fatal(got)
				}
			})
		}
	}
}

// The name led to p when it was read, and to q or a link to it when it is opened.
func TestSwappedBeforeOpening(t *testing.T) {
	keeping(t)
	f, dir := newFS(t)
	for _, name := range []string{"p", "q"} {
		check(t, os.Mkdir(filepath.Join(dir, name), 0o755))
	}
	check(t, os.Symlink("q", filepath.Join(dir, "l")))
	p := must(f.root.Lstat("p"))
	for _, name := range []string{"q", "l"} {
		if f.enter(f.root, name, p, time.Now()) != nil || len(opened(f)) != 0 {
			t.Fatal("took", name, "for p")
		}
	}
}

// Only so many stay open, the ones used last, and none for long.
func TestFoldersClose(t *testing.T) {
	keeping(t)
	synctest.Test(t, func(t *testing.T) {
		f, _ := newFS(t)
		_, x := tree(t, f)
		for i := range 3 * maxFolders {
			d := must(f.Mkdir(ctx, fsys.Root, fmt.Sprint(i), 0o755))
			file(t, f, d.Ino, "y", "")
			must(f.Getattr(ctx, x.Ino))
			if n := len(opened(f)); n > maxFolders {
				t.Fatal(n, "folders open")
			}
		}
		roots := opened(f)
		time.Sleep(handleIdle + 2*listAge)
		synctest.Wait()
		if n := len(opened(f)); n != 0 {
			t.Fatal(n, "idle folders open")
		}
		must(f.Getattr(ctx, x.Ino))
		roots = append(roots, opened(f)...)
		check(t, f.Close())
		for _, r := range roots {
			if _, err := r.Lstat("."); !errors.Is(err, os.ErrClosed) {
				t.Fatal("left open:", err)
			}
		}
	})
}

// Folders swap places, turn into links and back while others use them. Afterwards
// every name leads to what is on disk, and at no time to what is outside.
func TestFoldersSwappedInUse(t *testing.T) {
	keeping(t)
	f, dir := newFS(t)
	outside := t.TempDir()
	check(t, os.Mkdir(filepath.Join(outside, "in"), 0o755))
	check(t, os.WriteFile(filepath.Join(outside, "in", "x"), make([]byte, 999), 0o644))
	names := []string{"p", "q", "r"}
	for i, name := range names {
		check(t, os.MkdirAll(filepath.Join(dir, name, "in"), 0o755))
		check(t, os.WriteFile(filepath.Join(dir, name, "in", "x"), make([]byte, i+1), 0o644))
	}
	at := func(name string) string { return filepath.Join(dir, name) }
	rounds := 40
	if testing.Short() {
		rounds = 15
	}
	for round := range rounds {
		stop := make(chan struct{})
		done := make(chan struct{})
		for w := range 4 {
			go func() {
				defer func() { done <- struct{}{} }()
				for i := 0; ; i++ {
					select {
					case <-stop:
						return
					default:
					}
					for _, name := range names {
						if a, err := walk(f, name, "in", "x"); err == nil && a.Size == 999 {
							t.Error("led outside")
						}
						if d, err := walk(f, name, "in"); err == nil && w == 0 {
							a, b := fmt.Sprint("n", i), fmt.Sprint("m", i)
							f.Create(ctx, d.Ino, a, 0o644, true)
							f.Rename(ctx, d.Ino, a, d.Ino, b, false)
							f.Remove(ctx, d.Ino, b)
						}
					}
				}
			}()
		}
		finish := func() {
			close(stop)
			for range 4 {
				<-done
			}
		}
		r := rand.New(rand.NewPCG(uint64(round), 1))
		for range 60 {
			i := r.IntN(3)
			a, b := names[i], names[(i+1)%3]
			target := []string{b, outside}[r.IntN(2)]
			made := a
			err := os.Rename(at(a), at("tmp"))
			if err == nil {
				err = os.Symlink(target, at(a))
			}
			if err == nil {
				runtime.Gosched()
				check(t, os.Remove(at(a)))
				err = os.Rename(at(b), at(a))
			}
			if err == nil {
				made = b
				err = os.Rename(at("tmp"), at(b))
			}
			// macOS sometimes goes on refusing a name that was just renamed away
			// while others look it up, with or without this package.
			if runtime.GOOS == "darwin" && errors.Is(err, fs.ErrExist) && !slices.ContainsFunc(must(os.ReadDir(dir)), func(e fs.DirEntry) bool { return e.Name() == made }) {
				finish()
				t.Skip("macOS refuses a name that is not there:", err)
			}
			check(t, err)
		}
		finish()
		if got := must(os.ReadDir(filepath.Join(outside, "in"))); len(got) != 1 {
			t.Fatal("made outside:", got)
		}
		for _, name := range names {
			got, err := walk(f, name, "in", "x")
			check(t, err)
			if info := must(os.Lstat(filepath.Join(at(name), "in", "x"))); got.Size != info.Size() {
				t.Fatalf("%s has %d bytes, seen as %d", name, info.Size(), got.Size)
			}
		}
	}
	if got := slices.Sorted(func(yield func(string) bool) {
		for _, e := range must(os.ReadDir(dir)) {
			if !yield(e.Name()) {
				return
			}
		}
	}); !slices.Equal(got, names) {
		t.Fatal(got)
	}
}
