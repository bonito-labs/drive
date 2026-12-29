package localdir

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/mount/fsys"
)

var ctx = context.Background()

func newFS(t testing.TB) (*FS, string) {
	dir := filepath.Join(t.TempDir(), "local")
	f, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f, dir
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func want(t *testing.T, err error, e syscall.Errno) {
	t.Helper()
	if err != e {
		t.Fatalf("error %v (%T), want %v", err, err, e)
	}
}

func content(t *testing.T, f *FS, ino fsys.Ino) string {
	t.Helper()
	p := make([]byte, 100)
	n, eof, err := f.Read(ctx, ino, p, 0)
	check(t, err)
	if !eof {
		t.Fatal("no eof")
	}
	return string(p[:n])
}

func file(t *testing.T, f *FS, dir fsys.Ino, name, data string) fsys.Attr {
	t.Helper()
	a, err := f.Create(ctx, dir, name, 0o644, true)
	check(t, err)
	check(t, f.Write(ctx, a.Ino, []byte(data), 0))
	return must(f.Getattr(ctx, a.Ino))
}

func names(t *testing.T, f *FS, dir fsys.Ino, page int) []string {
	t.Helper()
	var out []string
	var after uint64
	for {
		ents, eof, err := f.Readdir(ctx, dir, after, page)
		check(t, err)
		for _, e := range ents {
			if e.Cookie <= after || e.Cookie <= fsys.FirstCookie {
				t.Fatalf("cookie %d after %d", e.Cookie, after)
			}
			out, after = append(out, e.Name), e.Cookie
		}
		if eof {
			slices.Sort(out)
			return out
		}
	}
}

func TestBasics(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows shows no drive as a folder")
	}
	f, dir := newFS(t)
	d, err := f.Mkdir(ctx, fsys.Root, "d", 0o755)
	check(t, err)
	a := file(t, f, d.Ino, "a", "hello")
	if a.Ino <= fsys.LocalBit || a.Type != fsys.File || a.Size != 5 || a.Nlink != 1 || d.Type != fsys.Folder {
		t.Fatalf("%+v %+v", a, d)
	}
	if got := content(t, f, a.Ino); got != "hello" {
		t.Fatal(got)
	}
	if p := must(f.Path(a.Ino)); p != filepath.Join(dir, "d", "a") {
		t.Fatal(p)
	}
	if p := must(f.Parent(ctx, a.Ino)); p != d.Ino {
		t.Fatal(p)
	}
	if p := must(f.Parent(ctx, fsys.Root)); p != fsys.Root {
		t.Fatal(p)
	}
	if got := must(f.Lookup(ctx, d.Ino, "a")); got.Ino != a.Ino {
		t.Fatal(got)
	}
	if got := must(f.Create(ctx, d.Ino, "a", 0o600, false)); got.Ino != a.Ino || got.Size != 5 {
		t.Fatal(got)
	}
	_, err = f.Create(ctx, d.Ino, "a", 0o600, true)
	want(t, err, syscall.EEXIST)
	_, err = f.Mkdir(ctx, d.Ino, "a", 0o700)
	want(t, err, syscall.EEXIST)
	_, err = f.Lookup(ctx, d.Ino, "no")
	want(t, err, syscall.ENOENT)
	_, err = f.Lookup(ctx, a.Ino, "no")
	want(t, err, syscall.ENOTDIR)
	for _, bad := range []string{"", ".", "..", "a/b", "x\x00"} {
		_, err = f.Create(ctx, d.Ino, bad, 0o600, true)
		want(t, err, syscall.EINVAL)
		want(t, f.Remove(ctx, d.Ino, bad), syscall.EINVAL)
	}
	_, err = f.Create(ctx, d.Ino, string(make([]byte, 0, 1))+fmt.Sprintf("%0300d", 0), 0o600, true)
	want(t, err, syscall.ENAMETOOLONG)

	size, mode, when := int64(2), uint32(0o755), time.Unix(1000, 0)
	got := must(f.Setattr(ctx, a.Ino, fsys.SetAttr{Size: &size, Mode: &mode, ModTime: &when}))
	if got.Size != 2 || !got.ModTime.Equal(when) || (runtime.GOOS != "windows" && got.Mode != mode) {
		t.Fatalf("%+v", got)
	}
	_, err = f.Setattr(ctx, d.Ino, fsys.SetAttr{Size: &size})
	want(t, err, syscall.EISDIR)
	check(t, f.Sync(ctx, a.Ino))
	check(t, f.Sync(ctx, d.Ino))
	_, _, err = f.Read(ctx, d.Ino, make([]byte, 1), 0)
	want(t, err, syscall.EISDIR)

	want(t, f.Rmdir(ctx, fsys.Root, "d"), syscall.ENOTEMPTY)
	want(t, f.Remove(ctx, fsys.Root, "d"), syscall.EISDIR)
	want(t, f.Rmdir(ctx, d.Ino, "a"), syscall.ENOTDIR)
	check(t, f.Remove(ctx, d.Ino, "a"))
	want(t, f.Remove(ctx, d.Ino, "a"), syscall.ENOENT)
	check(t, f.Rmdir(ctx, fsys.Root, "d"))
	_, err = f.Getattr(ctx, d.Ino)
	want(t, err, syscall.ESTALE)
	if s := must(f.Statfs(ctx)); s.Total == 0 || s.Free > s.Total {
		t.Fatal(s)
	}
}

func TestOutsideChanges(t *testing.T) {
	f, dir := newFS(t)
	p := filepath.Join(dir, "x")
	check(t, os.WriteFile(p, []byte("one"), 0o644))
	a := must(f.Lookup(ctx, fsys.Root, "x"))
	check(t, os.WriteFile(p, []byte("longer"), 0o644))
	if got := must(f.Getattr(ctx, a.Ino)); got.Size != 6 {
		t.Fatal(got)
	}
	check(t, os.WriteFile(p+".new", []byte("new"), 0o644))
	check(t, os.Rename(p+".new", p))
	b := must(f.Lookup(ctx, fsys.Root, "x"))
	if b.Ino == a.Ino || content(t, f, b.Ino) != "new" {
		t.Fatal("replaced file kept its number")
	}
	_, err := f.Getattr(ctx, a.Ino)
	want(t, err, syscall.ESTALE)
	check(t, os.Remove(p))
	// Read a moment ago, so still readable by number.
	if content(t, f, b.Ino) != "new" {
		t.Fatal("gone")
	}
	if got := must(f.Getattr(ctx, b.Ino)); got.Nlink != 0 {
		t.Fatal(got)
	}
	_, err = f.Lookup(ctx, fsys.Root, "x")
	want(t, err, syscall.ENOENT)
	check(t, os.WriteFile(p, []byte("again"), 0o644))
	if c := must(f.Lookup(ctx, fsys.Root, "x")); c.Ino == b.Ino || c.Ino == a.Ino {
		t.Fatal("number reused")
	}
	check(t, os.WriteFile(filepath.Join(dir, "y"), nil, 0o644))
	if got := names(t, f, fsys.Root, 10); !slices.Equal(got, []string{"x", "y"}) {
		t.Fatal(got)
	}
}

func TestUnlinkedAndOpen(t *testing.T) {
	f, _ := newFS(t)
	a := file(t, f, fsys.Root, "a", "data")
	check(t, f.Open(ctx, a.Ino, true))
	check(t, f.Remove(ctx, fsys.Root, "a"))
	check(t, f.Write(ctx, a.Ino, []byte("D"), 0))
	for i := range 2 * maxHandles {
		file(t, f, fsys.Root, fmt.Sprint(i), "z")
	}
	if len(f.handles) > maxHandles {
		t.Fatal(len(f.handles))
	}
	if got := content(t, f, a.Ino); got != "Data" {
		t.Fatal(got)
	}
	size := int64(1)
	if got := must(f.Setattr(ctx, a.Ino, fsys.SetAttr{Size: &size})); got.Size != 1 || got.Nlink != 0 {
		t.Fatal(got)
	}
	f.Release(ctx, a.Ino, true)
	for i := range 2 * maxHandles {
		content(t, f, must(f.Lookup(ctx, fsys.Root, fmt.Sprint(i))).Ino)
	}
	_, _, err := f.Read(ctx, a.Ino, make([]byte, 1), 0)
	want(t, err, syscall.ESTALE)
}

func TestHardLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links are not seen")
	}
	f, dir := newFS(t)
	a := file(t, f, fsys.Root, "a", "v")
	b := must(f.Link(ctx, a.Ino, fsys.Root, "b"))
	if b.Ino != a.Ino || b.Nlink != 2 {
		t.Fatal(b)
	}
	if got := names(t, f, fsys.Root, 1); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatal(got)
	}
	_, err := f.Link(ctx, a.Ino, fsys.Root, "b")
	want(t, err, syscall.EEXIST)
	check(t, f.Rename(ctx, fsys.Root, "a", fsys.Root, "b", false))
	check(t, f.Remove(ctx, fsys.Root, "a"))
	if got := must(f.Getattr(ctx, a.Ino)); got.Nlink != 1 {
		t.Fatal(got)
	}
	if must(f.Path(a.Ino)) != filepath.Join(dir, "b") {
		t.Fatal("path")
	}

	// Links made outside, the second name seen first.
	check(t, os.WriteFile(filepath.Join(dir, "c"), nil, 0o644))
	c := must(f.Lookup(ctx, fsys.Root, "c"))
	check(t, os.Link(filepath.Join(dir, "c"), filepath.Join(dir, "d")))
	if d := must(f.Lookup(ctx, fsys.Root, "d")); d.Ino != c.Ino {
		t.Fatal(c, d)
	}
	check(t, f.Rename(ctx, fsys.Root, "d", fsys.Root, "e", false))
	check(t, f.Remove(ctx, fsys.Root, "c"))
	if e := must(f.Lookup(ctx, fsys.Root, "e")); e.Ino != c.Ino {
		t.Fatal(c, e)
	}
}

func TestSymlinksStayInside(t *testing.T) {
	f, dir := newFS(t)
	out := t.TempDir()
	check(t, os.WriteFile(filepath.Join(out, "secret"), []byte("s"), 0o600))
	l, err := f.Symlink(ctx, fsys.Root, "out", out)
	if errors.Is(err, syscall.EACCES) {
		t.Skip("no right to make links")
	}
	check(t, err)
	if l.Type != fsys.Symlink || must(f.Readlink(ctx, l.Ino)) != out {
		t.Fatal(l)
	}
	s := must(f.Symlink(ctx, fsys.Root, "s", filepath.Join(out, "secret")))
	_, err = f.Lookup(ctx, l.Ino, "secret")
	want(t, err, syscall.ENOTDIR)
	_, _, err = f.Read(ctx, s.Ino, make([]byte, 1), 0)
	want(t, err, syscall.EINVAL)
	if err := f.Write(ctx, s.Ino, []byte("x"), 0); err == nil {
		t.Fatal("wrote through a link")
	}
	mode, when := uint32(0o777), time.Unix(1, 0)
	must(f.Setattr(ctx, s.Ino, fsys.SetAttr{Mode: &mode, ModTime: &when}))
	if info := must(os.Stat(filepath.Join(out, "secret"))); info.ModTime().Unix() == 1 || info.Mode().Perm() == 0o777 {
		t.Fatal("changed through a link")
	}

	// A folder swapped for a link from outside.
	d := must(f.Mkdir(ctx, fsys.Root, "d", 0o700))
	a := file(t, f, d.Ino, "secret", "mine")
	check(t, os.RemoveAll(filepath.Join(dir, "d")))
	check(t, os.Symlink(out, filepath.Join(dir, "d")))
	if got := content(t, f, a.Ino); got != "mine" {
		t.Fatal(got)
	}
	_, err = f.Lookup(ctx, d.Ino, "secret")
	if err == nil {
		t.Fatal("followed out")
	}
}

func TestRename(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows shows no drive as a folder")
	}
	f, _ := newFS(t)
	d := must(f.Mkdir(ctx, fsys.Root, "d", 0o700))
	sub := must(f.Mkdir(ctx, d.Ino, "sub", 0o700))
	a := file(t, f, sub.Ino, "a", "deep")
	check(t, f.Open(ctx, a.Ino, true))
	check(t, f.Rename(ctx, fsys.Root, "d", fsys.Root, "e", false))
	check(t, f.Write(ctx, a.Ino, []byte("D"), 0))
	if content(t, f, a.Ino) != "Deep" || must(f.Lookup(ctx, sub.Ino, "a")).Ino != a.Ino {
		t.Fatal("lost below a renamed folder")
	}
	f.Release(ctx, a.Ino, true)
	want(t, f.Rename(ctx, fsys.Root, "e", sub.Ino, "x", false), syscall.EINVAL)

	b := file(t, f, fsys.Root, "b", "b")
	c := file(t, f, fsys.Root, "c", "c")
	want(t, f.Rename(ctx, fsys.Root, "b", fsys.Root, "c", true), syscall.EEXIST)
	want(t, f.Rename(ctx, fsys.Root, "b", fsys.Root, "e", false), syscall.EISDIR)
	want(t, f.Rename(ctx, fsys.Root, "e", fsys.Root, "b", false), syscall.ENOTDIR)
	check(t, f.Rename(ctx, fsys.Root, "b", fsys.Root, "c", false))
	if must(f.Lookup(ctx, fsys.Root, "c")).Ino != b.Ino {
		t.Fatal("moved number")
	}
	// c was written a moment ago.
	if content(t, f, c.Ino) != "c" {
		t.Fatal("replaced file")
	}
	check(t, f.Rename(ctx, fsys.Root, "c", fsys.Root, "C", true))
	if must(f.Lookup(ctx, fsys.Root, "C")).Ino != b.Ino {
		t.Fatal("case-only")
	}
	if got := names(t, f, fsys.Root, 10); !slices.Equal(got, []string{"C", "e"}) {
		t.Fatal(got)
	}
	empty := must(f.Mkdir(ctx, fsys.Root, "empty", 0o700))
	check(t, f.Rename(ctx, fsys.Root, "e", fsys.Root, "empty", false))
	_, err := f.Getattr(ctx, empty.Ino)
	want(t, err, syscall.ESTALE)
	if must(f.Lookup(ctx, fsys.Root, "empty")).Ino != d.Ino {
		t.Fatal("folder number")
	}
}

func TestOtherSpelling(t *testing.T) {
	f, dir := newFS(t)
	a := file(t, f, fsys.Root, "Name", "x")
	if _, err := os.Lstat(filepath.Join(dir, "name")); err != nil {
		t.Skip("case matters on this disk")
	}
	if got := must(f.Lookup(ctx, fsys.Root, "NAME")); got.Ino != a.Ino {
		t.Fatal(got)
	}
	check(t, f.Remove(ctx, fsys.Root, "name"))
	if got := names(t, f, fsys.Root, 10); len(got) != 0 || len(f.dents) != 0 {
		t.Fatal(got, f.dents)
	}
}

func TestRenameToRememberedSpelling(t *testing.T) {
	f, dir := newFS(t)
	a := file(t, f, fsys.Root, "Name", "x")
	if _, err := os.Lstat(filepath.Join(dir, "name")); err != nil {
		t.Skip("case matters on this disk")
	}
	check(t, f.Rename(ctx, fsys.Root, "NAME", fsys.Root, "Name", false))
	if got := must(f.Lookup(ctx, fsys.Root, "Name")); got.Ino != a.Ino {
		t.Fatal(got.Ino, a.Ino)
	}
}

func TestReplacementUnderOtherSpelling(t *testing.T) {
	f, dir := newFS(t)
	old := file(t, f, fsys.Root, "Name", "x")
	if _, err := os.Lstat(filepath.Join(dir, "name")); err != nil {
		t.Skip("case matters on this disk")
	}
	check(t, os.Rename(filepath.Join(dir, "Name"), filepath.Join(dir, "kept")))
	check(t, os.WriteFile(filepath.Join(dir, "NAME"), []byte("new"), 0o644))
	got := must(f.Lookup(ctx, fsys.Root, "NAME"))
	if a := must(f.Getattr(ctx, old.Ino)); a.Nlink != 0 {
		t.Fatal("old file is still named", a)
	}
	if p := must(f.Path(got.Ino)); p != filepath.Join(dir, "NAME") {
		t.Fatal(p)
	}
}

func TestListingWhileChanging(t *testing.T) {
	f, dir := newFS(t)
	for i := range 500 {
		check(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%04d", i)), nil, 0o600))
	}
	seen := map[string]int{}
	var after uint64
	added := 0
	for {
		ents, eof, err := f.Readdir(ctx, fsys.Root, after, 37)
		check(t, err)
		for i, e := range ents {
			seen[e.Name]++
			after = e.Cookie
			switch {
			case i%2 == 0:
				check(t, f.Remove(ctx, fsys.Root, e.Name))
			case i%5 == 0 && added < 50:
				// Replaced from outside under the same name.
				p := filepath.Join(dir, e.Name)
				check(t, os.WriteFile(p+".tmp", nil, 0o600))
				check(t, os.Rename(p+".tmp", p))
				added++
			}
		}
		if eof {
			break
		}
	}
	for i := range 500 {
		if n := seen[fmt.Sprintf("f%04d", i)]; n != 1 {
			t.Fatalf("name %d seen %d times", i, n)
		}
	}
}

func TestConcurrent(t *testing.T) {
	f, _ := newFS(t)
	d := must(f.Mkdir(ctx, fsys.Root, "d", 0o700))
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Go(func() {
			for i := range 60 {
				name, other := fmt.Sprint(w, "-", i), fmt.Sprint("shared", i%3)
				a, err := f.Create(ctx, d.Ino, name, 0o600, true)
				if err != nil {
					t.Error(err)
					return
				}
				if err := f.Write(ctx, a.Ino, []byte(name), 0); err != nil {
					t.Error(err)
				}
				f.Open(ctx, a.Ino, false)
				f.Rename(ctx, d.Ino, name, d.Ino, other, false)
				f.Read(ctx, a.Ino, make([]byte, 8), 0)
				f.Lookup(ctx, d.Ino, other)
				f.Readdir(ctx, d.Ino, 0, 100)
				f.Getattr(ctx, a.Ino)
				f.Release(ctx, a.Ino, false)
				if i%4 == 0 {
					f.Remove(ctx, d.Ino, other)
				}
			}
		})
	}
	wg.Wait()
}

func BenchmarkList10000(b *testing.B) {
	f, dir := newFS(b)
	for i := range 10000 {
		os.WriteFile(filepath.Join(dir, fmt.Sprint(i)), nil, 0o600)
	}
	list := func(page int) {
		var after uint64
		for eof := false; !eof; {
			var ents []fsys.DirEntry
			var err error
			if ents, eof, err = f.Readdir(ctx, fsys.Root, after, page); err != nil {
				b.Fatal(err)
			}
			after = ents[len(ents)-1].Cookie
		}
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	start := time.Now()
	list(10000)
	first := time.Since(start)
	clear(f.lists)
	runtime.GC()
	runtime.ReadMemStats(&after)
	b.ResetTimer()
	for b.Loop() {
		list(500)
	}
	b.ReportMetric(float64(first.Milliseconds()), "first-ms")
	b.ReportMetric(float64(after.HeapAlloc-before.HeapAlloc)/10000, "heap-B/file")
}
