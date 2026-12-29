package vfs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/fsys"
)

// flaky is a drive behind a bad network.
type flaky struct {
	api.Drive
	name  string
	down  atomic.Bool
	gone  atomic.Bool // the server does not show the drive
	calls atomic.Int64
	mu    sync.Mutex
	rng   *rand.Rand
	fail  float64 // share of calls that fail, half of them after they were applied
	reads atomic.Int64
	bytes atomic.Int64
	ops   func(api.CommitRequest)
	hold  chan struct{} // commits wait for it
	held  atomic.Int64  // commits that waited
	cut   context.CancelFunc
}

var errDown = api.Errorf(api.CodeUnavailable, "The server is away.")

func (d *flaky) roll() (before, after bool) {
	if d.down.Load() {
		return true, false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.fail == 0 {
		return false, false
	}
	x := d.rng.Float64()
	return x < d.fail/2, x >= d.fail/2 && x < d.fail
}

func call[T any](d *flaky, do func() (T, error)) (T, error) {
	var none T
	d.calls.Add(1)
	if d.gone.Load() {
		return none, api.Errorf(api.CodeNotFound, "There is no such drive.")
	}
	before, after := d.roll()
	if before {
		return none, errDown
	}
	out, err := do()
	if after || d.down.Load() {
		return none, errDown
	}
	return out, err
}

func (d *flaky) Info(ctx context.Context) (api.DriveInfo, error) {
	return call(d, func() (api.DriveInfo, error) { return d.Drive.Info(ctx) })
}
func (d *flaky) List(ctx context.Context, o api.ListOptions) (api.EntryPage, error) {
	o.Limit = 7
	return call(d, func() (api.EntryPage, error) { return d.Drive.List(ctx, o) })
}
func (d *flaky) Manifest(ctx context.Context, id string, rev int64) (api.Manifest, error) {
	return call(d, func() (api.Manifest, error) { return d.Drive.Manifest(ctx, id, rev) })
}
func (d *flaky) ReadBlock(ctx context.Context, hash string, off, n int64) (io.ReadCloser, error) {
	r, err := call(d, func() (io.ReadCloser, error) { return d.Drive.ReadBlock(ctx, hash, off, n) })
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(r)
	d.reads.Add(1)
	d.bytes.Add(int64(len(data)))
	return io.NopCloser(bytes.NewReader(data)), err
}
func (d *flaky) MissingBlocks(ctx context.Context, h []string) ([]string, error) {
	return call(d, func() ([]string, error) { return d.Drive.MissingBlocks(ctx, h) })
}
func (d *flaky) PutBlock(ctx context.Context, h string, data []byte) error {
	_, err := call(d, func() (int, error) { return 0, d.Drive.PutBlock(ctx, h, data) })
	return err
}
func (d *flaky) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	d.mu.Lock()
	hold := d.hold
	d.mu.Unlock()
	if hold != nil {
		d.held.Add(1)
		select {
		case <-hold:
		case <-ctx.Done():
			return api.CommitResult{}, ctx.Err()
		}
	}
	return call(d, func() (api.CommitResult, error) {
		if d.ops != nil {
			d.ops(req)
		}
		return d.Drive.Commit(ctx, req)
	})
}

func (d *flaky) Changes(ctx context.Context, after int64, limit int) (api.ChangePage, error) {
	return call(d, func() (api.ChangePage, error) { return d.Drive.Changes(ctx, after, 3) })
}
func (d *flaky) Watch(ctx context.Context, after int64) (<-chan int64, error) {
	ctx, cancel := context.WithCancel(ctx)
	d.mu.Lock()
	d.cut = cancel
	d.mu.Unlock()
	return call(d, func() (<-chan int64, error) { return d.Drive.Watch(ctx, after) })
}

// partition cuts the network, also under a call that waits.
func (d *flaky) partition(down bool) {
	d.down.Store(down)
	d.mu.Lock()
	defer d.mu.Unlock()
	if down && d.cut != nil {
		d.cut()
	}
}

// rig is one computer with the drive mounted.
type rig struct {
	t     testing.TB
	name  string
	dir   string
	drive *flaky
	fs    *FS
}

func actor(name string) api.Actor {
	return api.Actor{User: "usr_" + name, Name: name, Label: name + "'s laptop", Kind: api.DeviceToken}
}

func newRig(t testing.TB, m *apitest.Mem, name string) *rig {
	t.Helper()
	r := &rig{t: t, name: name, dir: filepath.Join(t.TempDir(), name)}
	r.drive = &flaky{name: name, Drive: m.Open(apitest.Grant{Actor: actor(name)}), rng: rand.New(rand.NewPCG(1, uint64(len(name))))}
	r.open()
	t.Cleanup(func() {
		if r.fs != nil {
			r.fs.Close()
		}
	})
	return r
}

func (r *rig) open() {
	r.t.Helper()
	me := actor(r.name)
	// Each rig has its own user and label, whether it signs in as a person or a sandbox.
	own := func(by api.Actor) bool { return by.User == me.User && by.Label == me.Label }
	fs, err := Open(context.Background(), Options{Drive: r.drive, Dir: r.dir, Cache: 64 << 20, Own: own, Log: func(f string, a ...any) {
		if testing.Verbose() {
			fmt.Printf("%s %s: "+f+"\n", append([]any{time.Now().Format("05.000"), r.drive.name}, a...)...)
		}
	}})
	if err != nil {
		r.t.Fatal(err)
	}
	r.fs = fs
}

// crash ends the FS like kill -9 does: what was not on disk is lost.
func (r *rig) crash() {
	r.fs.journal.abandon()
	r.fs.shut()
	r.fs = nil
}

var bg = context.Background()

func (r *rig) walk(path string) (fsys.Ino, error) {
	ino := fsys.Root
	if path == "" {
		return ino, nil
	}
	for part := range strings.SplitSeq(path, "/") {
		a, err := r.fs.Lookup(bg, ino, part)
		if err != nil {
			return 0, err
		}
		ino = a.Ino
	}
	return ino, nil
}

func splitPath(path string) (string, string) {
	i := strings.LastIndexByte(path, '/')
	return path[:max(i, 0)], path[i+1:]
}

// save writes a file the way cat > file does over NFS.
func (r *rig) save(path, text string) error {
	dir, name := splitPath(path)
	d, err := r.walk(dir)
	if err != nil {
		return err
	}
	a, err := r.fs.Lookup(bg, d, name)
	if errors.Is(err, syscall.ENOENT) {
		a, err = r.fs.Create(bg, d, name, 0o644, false)
	}
	if err != nil {
		return err
	}
	zero := int64(0)
	if _, err := r.fs.Setattr(bg, a.Ino, fsys.SetAttr{Size: &zero}); err != nil {
		return err
	}
	if err := r.fs.Write(bg, a.Ino, []byte(text), 0); err != nil {
		return err
	}
	return r.fs.Sync(bg, a.Ino)
}

func (r *rig) read(path string) (string, error) {
	ino, err := r.walk(path)
	if err != nil {
		return "", err
	}
	return r.readIno(ino)
}

func (r *rig) readIno(ino fsys.Ino) (string, error) {
	var out []byte
	buf := make([]byte, 1<<20)
	for {
		n, eof, err := r.fs.Read(bg, ino, buf, int64(len(out)))
		if errors.Is(err, syscall.EAGAIN) {
			continue
		}
		if err != nil {
			return "", err
		}
		out = append(out, buf[:n]...)
		if eof {
			return string(out), nil
		}
	}
}

func (r *rig) remove(path string) error {
	dir, name := splitPath(path)
	d, err := r.walk(dir)
	if err != nil {
		return err
	}
	return r.fs.Remove(bg, d, name)
}

func (r *rig) mkdir(path string) error {
	dir, name := splitPath(path)
	d, err := r.walk(dir)
	if err != nil {
		return err
	}
	_, err = r.fs.Mkdir(bg, d, name, 0o755)
	return err
}

func (r *rig) move(from, to string) error {
	fd, fn := splitPath(from)
	td, tn := splitPath(to)
	a, err := r.walk(fd)
	if err != nil {
		return err
	}
	b, err := r.walk(td)
	if err != nil {
		return err
	}
	return r.fs.Rename(bg, a, fn, b, tn, false)
}

func (r *rig) list(dir fsys.Ino, prefix string, into map[string]string) error {
	var after uint64
	for {
		list, end, err := r.fs.Readdir(bg, dir, after, 5)
		if err != nil {
			return fmt.Errorf("list %s: %w", prefix, err)
		}
		for _, e := range list {
			after = e.Cookie
			p := prefix + e.Name
			if e.Attr.Type == fsys.Folder {
				into[p+"/"] = ""
				if err := r.list(e.Attr.Ino, p+"/", into); err != nil {
					return err
				}
				continue
			}
			text, err := r.readIno(e.Attr.Ino)
			if err != nil {
				return fmt.Errorf("read %s: %w", p, err)
			}
			into[p] = text
		}
		if end {
			return nil
		}
	}
}

// tree reads everything. What changes while it reads makes it start again.
func (r *rig) tree() map[string]string {
	r.t.Helper()
	for try := 0; ; try++ {
		out := map[string]string{}
		err := r.list(fsys.Root, "", out)
		if err == nil {
			return out
		}
		if try > 20 {
			r.t.Fatalf("%s: %v", r.name, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (r *rig) do(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatalf("%s: %v", r.name, err)
	}
}

func (r *rig) flush() {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(bg, 20*time.Second)
	defer cancel()
	if left := r.fs.Flush(ctx); left != 0 {
		r.t.Fatalf("%s: %d changes left: %+v", r.name, left, r.fs.Status())
	}
}

func (r *rig) waitFor(what string, ok func() bool) {
	r.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			r.t.Fatalf("%s: no %s. Tree: %q Status: %+v", r.name, what, r.tree(), r.fs.Status())
		}
	}
}

func (r *rig) waitRead(path, want string) {
	r.t.Helper()
	r.waitFor(fmt.Sprintf("%q in %s", want, path), func() bool { got, _ := r.read(path); return got == want })
}

// server reads the drive itself.
func server(t testing.TB, m *apitest.Mem) map[string]string {
	t.Helper()
	d := m.Open(apitest.Grant{Actor: actor("reader")})
	out := map[string]string{}
	page, err := d.List(bg, api.ListOptions{Recursive: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range page.Entries {
		if e.Kind == api.Folder {
			out[e.Path+"/"] = ""
			continue
		}
		data, err := apitest.ReadAll(bg, d, e.ID, e.Rev)
		if err != nil {
			t.Fatal(err)
		}
		out[e.Path] = string(data)
	}
	return out
}

func history(t testing.TB, m *apitest.Mem, path string) []api.Change {
	t.Helper()
	d := m.Open(apitest.Grant{Actor: actor("reader")})
	e, err := d.Stat(bg, path)
	if err != nil {
		t.Fatal(err)
	}
	page, err := d.History(bg, api.HistoryOptions{ID: e.ID})
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(page.Changes)
	return page.Changes
}

func kinds(changes []api.Change) string {
	var out []string
	for _, c := range changes {
		out = append(out, string(c.Kind))
	}
	return strings.Join(out, " ")
}

func equal(t testing.TB, what string, got, want map[string]string) {
	t.Helper()
	for k, v := range want {
		if g, ok := got[k]; !ok || g != v {
			t.Errorf("%s: %q is %.80q, want %.80q", what, k, g, v)
		}
	}
	for k, v := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("%s: %q is extra: %.80q", what, k, v)
		}
	}
}

func TestShareBetweenTwo(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	a.do(a.mkdir("notes"))
	a.do(a.save("notes/plan.md", "one\n"))
	b.waitRead("notes/plan.md", "one\n")
	b.do(b.save("notes/plan.md", "two\n"))
	a.waitRead("notes/plan.md", "two\n")
	a.do(a.move("notes/plan.md", "notes/final.md"))
	b.waitRead("notes/final.md", "two\n")
	a.do(a.remove("notes/final.md"))
	b.waitFor("empty folder", func() bool { return len(b.tree()) == 1 })
	ino, err := a.walk("notes")
	a.do(err)
	_ = ino
	a.do(a.fs.Rmdir(bg, fsys.Root, "notes"))
	b.waitFor("empty drive", func() bool { return len(b.tree()) == 0 })
	a.flush()
	equal(t, "server", server(t, m), map[string]string{})
}

// When a program is slow to save by rename, its temporary file reaches the
// drive. Taking that away again must not wait for a person.
func TestSlowSaveByRename(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	want := map[string]string{}
	for i := range 12 {
		text := fmt.Sprint("save ", i)
		for _, part := range []string{text[:5] + fmt.Sprint(-i), text} {
			a.do(a.save(".notes.md.tmp", part))
			a.flush()
		}
		if server(t, m)[".notes.md.tmp"] != text {
			t.Fatal("the temporary file did not reach the drive, so this tests nothing")
		}
		a.do(a.move(".notes.md.tmp", "notes.md"))
		a.flush()
		want["notes.md"] = text
		equal(t, "server", server(t, m), want)
	}
}

func TestRestart(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	big := strings.Repeat("0123456789abcdef", 600_000) // three blocks
	a.do(a.save("big.bin", big))
	a.do(a.save("small.txt", "small"))
	b.waitRead("big.bin", big)
	b.waitRead("small.txt", "small")

	b.drive.partition(true)
	b.do(b.save("offline.txt", "made offline"))
	ino, err := b.walk("big.bin")
	b.do(err)
	b.do(b.fs.Write(bg, ino, []byte("CHANGED"), 5_000_000))
	b.do(b.move("small.txt", "moved.txt"))
	b.crash()
	b.open()
	want := big[:5_000_000] + "CHANGED" + big[5_000_007:]
	check := func(when string) {
		t.Helper()
		got := b.tree()
		equal(t, when, got, map[string]string{"big.bin": want, "offline.txt": "made offline", "moved.txt": "small"})
	}
	check("after the crash")
	if s := b.fs.Status(); s.Unsent != 3 || s.State != Offline {
		t.Fatalf("status %+v", s)
	}
	b.do(b.fs.Close())
	b.open()
	check("after closing")
	b.drive.partition(false)
	b.flush()
	equal(t, "server", server(t, m), map[string]string{"big.bin": want, "offline.txt": "made offline", "moved.txt": "small"})
	if got := kinds(history(t, m, "moved.txt")); got != "put move" {
		t.Errorf("history of the moved file: %s", got)
	}
}

func TestWaiting(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	a.do(a.mkdir("d"))
	a.do(a.save("d/gone", "1"))
	a.do(a.save("d/kept", "1"))
	a.flush()
	a.drive.partition(true)
	a.do(a.remove("d/gone"))
	a.do(a.save("d/new", "2"))
	if _, err := Waiting(a.dir); !errors.Is(err, ErrBusy) {
		t.Errorf("while it runs: %v", err)
	}
	a.do(a.fs.Close())
	a.fs = nil
	got, err := Waiting(a.dir)
	if fmt.Sprint(got) != "[d/gone d/new]" || err != nil {
		t.Errorf("%q %v", got, err)
	}
}

func TestAtomicSaves(t *testing.T) {
	t.Parallel()
	type step func(r *rig) error
	for name, steps := range map[string][]step{
		"temp then rename": {
			func(r *rig) error { return r.save("doc.txt.tmp", "new") },
			func(r *rig) error { return r.move("doc.txt.tmp", "doc.txt") },
		},
		"backup, write, delete backup": {
			func(r *rig) error { return r.move("doc.txt", "doc.txt~") },
			func(r *rig) error { return r.save("doc.txt", "new") },
			func(r *rig) error { return r.remove("doc.txt~") },
		},
		"backup, rename in, delete backup": {
			func(r *rig) error { return r.save("doc.txt.sb-1", "new") },
			func(r *rig) error { return r.move("doc.txt", "doc.txt.old") },
			func(r *rig) error { return r.move("doc.txt.sb-1", "doc.txt") },
			func(r *rig) error { return r.remove("doc.txt.old") },
		},
		"delete then write": {
			func(r *rig) error { return r.remove("doc.txt") },
			func(r *rig) error { return r.save("doc.txt", "new") },
		},
		"in place": {func(r *rig) error { return r.save("doc.txt", "new") }},
		"through a folder that stays here": {
			func(r *rig) error {
				d, err := r.fs.Mkdir(bg, fsys.Root, ".TemporaryItems", 0o700)
				if err != nil {
					return err
				}
				_, err = r.fs.Create(bg, d.Ino, "x", 0o600, true)
				return errors.Join(err, r.save(".TemporaryItems/doc.txt", "new"))
			},
			func(r *rig) error { return r.move("doc.txt", ".TemporaryItems/old") },
			func(r *rig) error { return r.move(".TemporaryItems/doc.txt", "doc.txt") },
			func(r *rig) error { return r.remove(".TemporaryItems/old") },
		},
	} {
		t.Run(name, func(t *testing.T) {
		again:
			m := apitest.NewMem("team")
			a := newRig(t, m, "ada")
			a.do(a.save("doc.txt", "old"))
			a.flush()
			for _, s := range steps {
				start := time.Now()
				a.do(s(a))
				if time.Since(start) > quietPlace*3/4 { // too slow to be the save of one program
					goto again
				}
			}
			a.waitFor("commit", func() bool { return server(t, m)["doc.txt"] == "new" })
			a.flush()
			equal(t, "server", server(t, m), map[string]string{"doc.txt": "new"})
			if got := kinds(history(t, m, "doc.txt")); got != "put put" {
				t.Errorf("history: %s, want one edit of the same file", got)
			}
			got := a.tree()
			for k := range got {
				if strings.HasPrefix(k, ".TemporaryItems") {
					delete(got, k)
				}
			}
			equal(t, "mount", got, map[string]string{"doc.txt": "new"})
		})
	}
}

func TestBackupKept(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	a.do(a.save("doc.txt", "old"))
	a.flush()
	a.do(a.move("doc.txt", "doc.txt~"))
	a.do(a.save("doc.txt", "new"))
	a.flush()
	equal(t, "server", server(t, m), map[string]string{"doc.txt": "new", "doc.txt~": "old"})
	if got := kinds(history(t, m, "doc.txt")); got != "put put" {
		t.Errorf("history: %s", got)
	}
}

func TestSwapNames(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	a.do(a.mkdir("x"))
	a.do(a.mkdir("y"))
	a.do(a.save("x/1", "from x"))
	a.do(a.save("y/2", "from y"))
	a.do(a.save("one", "1"))
	a.do(a.save("two", "2"))
	a.flush()
	a.drive.partition(true)
	for _, mv := range [][2]string{{"x", "t"}, {"y", "x"}, {"t", "y"}, {"one", "t"}, {"two", "one"}, {"t", "two"}} {
		a.do(a.move(mv[0], mv[1]))
	}
	// A folder that gives its name to something that was in it.
	a.do(a.mkdir("d"))
	a.drive.partition(false)
	a.flush()
	a.do(a.save("d/d", "inner"))
	a.flush()
	a.drive.partition(true)
	a.do(a.move("d/d", "tmp"))
	a.do(a.fs.Rmdir(bg, fsys.Root, "d"))
	a.do(a.move("tmp", "d"))
	a.drive.partition(false)
	a.flush()
	want := map[string]string{"y/": "", "y/1": "from x", "x/": "", "x/2": "from y", "two": "1", "one": "2", "d": "inner"}
	equal(t, "server", server(t, m), want)
	equal(t, "mount", a.tree(), want)
	for _, p := range []string{"two", "one", "d"} {
		if got := kinds(history(t, m, p)); !strings.HasPrefix(got, "put move") || strings.Contains(got, "delete") {
			t.Errorf("history of %s: %s", p, got)
		}
	}
}

func TestConflicts(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	base := "alpha\nbeta\ngamma\ndelta\nepsilon\n"
	a.do(a.save("list.txt", base))
	a.do(a.save("pic.bin", "\x00old"))
	a.do(a.save("gone.txt", "will go"))
	for _, p := range []string{"list.txt", "pic.bin", "gone.txt"} {
		b.waitFor(p, func() bool { _, err := b.read(p); return err == nil })
	}
	a.drive.partition(true)
	b.drive.partition(true)
	a.do(a.save("list.txt", strings.Replace(base, "alpha", "ALPHA", 1)))
	b.do(b.save("list.txt", strings.Replace(base, "epsilon", "EPSILON", 1)))
	a.do(a.save("pic.bin", "\x00ada"))
	b.do(b.save("pic.bin", "\x00bob"))
	a.do(a.remove("gone.txt"))
	b.do(b.save("gone.txt", "still wanted"))
	a.do(a.save("both.txt", "\x00 from ada"))
	b.do(b.save("both.txt", "\x00 from bob"))
	a.do(a.save("same.txt", "the same"))
	b.do(b.save("same.txt", "the same"))
	a.do(a.mkdir("dir"))
	b.do(b.mkdir("dir"))
	a.do(a.save("dir/a", "a"))
	b.do(b.save("dir/b", "b"))
	a.drive.partition(false)
	a.flush()
	b.drive.partition(false)
	b.flush()
	day := time.Now().UTC().Format(time.DateOnly)
	want := map[string]string{
		"list.txt": "ALPHA\nbeta\ngamma\ndelta\nEPSILON\n",
		"pic.bin":  "\x00ada", "pic (conflict bob's laptop " + day + ").bin": "\x00bob",
		"gone.txt": "still wanted",
		"both.txt": "\x00 from ada", "both (conflict bob's laptop " + day + ").txt": "\x00 from bob",
		"same.txt": "the same", "dir/": "", "dir/a": "a", "dir/b": "b",
	}
	equal(t, "server", server(t, m), want)
	for _, r := range []*rig{a, b} {
		r.waitFor("all news", func() bool { return r.fs.Seq() == a.seq(m) })
		equal(t, r.name, r.tree(), want)
		if got := len(r.fs.Status().Conflicts); got != 2 {
			t.Errorf("%s sees %d conflicts", r.name, got)
		}
	}
}

func (r *rig) seq(m *apitest.Mem) int64 {
	info, err := m.Open(apitest.Grant{Actor: actor("reader")}).Info(bg)
	r.do(err)
	return info.Seq
}

// An editor that still shows the old text saves it after a merge or a change
// from elsewhere came in. That must not take the other change back.
func TestSaveFromOldText(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	a.do(a.save("doc.txt", "one\ntwo\nthree\nfour\nfive\n"))
	b.waitRead("doc.txt", "one\ntwo\nthree\nfour\nfive\n")
	a.do(a.save("doc.txt", "ONE\ntwo\nthree\nfour\nfive\n"))
	a.flush()
	b.waitFor("news", func() bool { return b.fs.Seq() == b.seq(m) })
	// Bob's editor never read the new text.
	b.do(b.save("doc.txt", "one\ntwo\nthree\nfour\nFIVE\n"))
	b.flush()
	if got := server(t, m)["doc.txt"]; got != "ONE\ntwo\nthree\nfour\nFIVE\n" {
		t.Fatalf("got %q", got)
	}
	// The same after a merge that Bob's editor does not know of.
	b.do(b.save("doc.txt", "one\ntwo\nthree!\nfour\nFIVE\n"))
	b.flush()
	if got := server(t, m)["doc.txt"]; got != "ONE\ntwo\nthree!\nfour\nFIVE\n" {
		t.Fatalf("after a merge: got %q", got)
	}
	// A read already in progress may still return the unmerged text. Once
	// the editor sees the merge, putting the old text back is an ordinary edit.
	b.waitRead("doc.txt", "ONE\ntwo\nthree!\nfour\nFIVE\n")
	b.do(b.save("doc.txt", "one\n"))
	b.flush()
	equal(t, "server", server(t, m), map[string]string{"doc.txt": "one\n"})
}

func TestLocalOnly(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	a.do(a.mkdir("app"))
	a.do(a.save("app/main.go", "package main"))
	b.waitRead("app/main.go", "package main")
	b.do(b.mkdir("app/node_modules"))
	b.do(b.save("app/node_modules/x.js", "x"))
	b.do(b.save("app/.env", "SECRET=1"))
	b.do(b.save("app/.DS_Store", "junk"))
	b.do(b.move("app", "web"))
	b.flush()
	equal(t, "server", server(t, m), map[string]string{"web/": "", "web/main.go": "package main"})
	want := map[string]string{"web/": "", "web/main.go": "package main", "web/node_modules/": "", "web/node_modules/x.js": "x", "web/.env": "SECRET=1", "web/.DS_Store": "junk"}
	equal(t, "mount", b.tree(), want)
	// The folder goes away elsewhere. What only Bob has must stay.
	a.waitRead("web/main.go", "package main")
	a.do(a.remove("web/main.go"))
	a.do(a.fs.Rmdir(bg, fsys.Root, "web"))
	a.flush()
	delete(want, "web/main.go")
	b.waitFor("delete", func() bool { return len(b.tree()) == len(want) })
	equal(t, "mount", b.tree(), want)
	b.crash()
	b.open()
	b.waitFor("the delete again", func() bool { return len(b.tree()) == len(want) }) // the crash can forget it
	equal(t, "mount after a crash", b.tree(), want)
	if s := b.fs.Status(); s.Unsent != 0 {
		t.Errorf("unsent %d", s.Unsent)
	}
	b.do(b.save("web/new.txt", "new"))
	b.flush()
	equal(t, "server", server(t, m), map[string]string{"web/": "", "web/new.txt": "new"})
}

func TestOpenFileOutlivesItsName(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	a.do(a.save("log.txt", "first\n"))
	b.waitRead("log.txt", "first\n")
	ino, _ := b.walk("log.txt")
	a.do(a.remove("log.txt"))
	b.waitFor("delete", func() bool { _, err := b.read("log.txt"); return err != nil })
	if got, err := b.readIno(ino); got != "first\n" || err != nil {
		t.Fatalf("read after the delete: %q, %v", got, err)
	}
	// A file replaced while someone reads the middle of it keeps its bytes for the reader.
	old, new := strings.Repeat("o", 9<<20), strings.Repeat("n", 9<<20)
	a.do(a.save("film", old))
	b.waitRead("film", old)
	ino, _ = b.walk("film")
	buf := make([]byte, 1<<20)
	if _, _, err := b.fs.Read(bg, ino, buf, 0); err != nil {
		t.Fatal(err)
	}
	a.do(a.save("film", new))
	a.flush()
	for off := int64(1 << 20); off < int64(len(old)); off += 1 << 20 {
		time.Sleep(30 * time.Millisecond)
		if n, _, err := b.fs.Read(bg, ino, buf, off); err != nil || buf[0] != 'o' || buf[n-1] != 'o' {
			t.Fatalf("byte %d is of the new file (%v)", off, err)
		}
	}
	b.waitRead("film", new)
}

func TestSlowWriterIsNotCutInHalf(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	info, err := a.fs.Create(bg, fsys.Root, "export.mp4", 0o644, true)
	a.do(err)
	total := int64(0)
	for i := range 12 {
		a.do(a.fs.Write(bg, info.Ino, bytes.Repeat([]byte{byte(i)}, 100_000), total))
		total += 100_000
		if i == 6 {
			a.do(a.fs.Sync(bg, info.Ino)) // macOS does this now and then
		}
		time.Sleep(250 * time.Millisecond)
	}
	if got := server(t, m); len(got) != 0 {
		t.Fatalf("a half was sent: %d bytes", len(got["export.mp4"]))
	}
	a.do(a.fs.Sync(bg, info.Ino))
	a.waitFor("commit", func() bool { return int64(len(server(t, m)["export.mp4"])) == total })
}

func TestSaveIsQuick(t *testing.T) {
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	best, worst := time.Hour, time.Duration(0)
	for i := range 5 {
		time.Sleep(2 * quietSave)
		text := fmt.Sprint("version ", i)
		a.do(a.save("doc.txt", text))
		start := time.Now()
		b.waitRead("doc.txt", text)
		best, worst = min(best, time.Since(start)), max(worst, time.Since(start))
	}
	if best > quietSave || worst > 700*time.Millisecond {
		t.Errorf("saves took %v to %v to arrive", best, worst)
	}
}

func TestPassingNames(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"doc.txt~", ".doc.txt.swp", "4913", "a.txt.tmp", "x.ts.tmp.812.99", "doc.txt.sb-1f2e-abc", "~$plan.docx", "#a#", "film.mp4.part"} {
		if !passing(name) {
			t.Errorf("%s stays", name)
		}
	}
	for _, name := range []string{"doc.txt", "Plan", "2026 plan", "a.temperature.csv", "news.new.md", "é"} {
		if passing(name) {
			t.Errorf("%s does not stay", name)
		}
	}
}

func TestLostAnswer(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	a.do(a.save("old.txt", "v1"))
	a.flush()
	// The commit arrives, its answer does not, and the process dies.
	arrived := make(chan struct{})
	var once sync.Once
	a.drive.ops = func(req api.CommitRequest) {
		if _, err := a.drive.Drive.Commit(bg, req); err != nil {
			t.Error(err)
		}
		a.drive.down.Store(true)
		once.Do(func() { close(arrived) })
	}
	a.do(a.save("old.txt", "v2"))
	a.do(a.save("new.txt", "n1"))
	a.do(a.mkdir("folder"))
	<-arrived
	a.crash()
	a.open()
	a.drive.ops = nil
	a.do(a.save("old.txt", "v3"))
	a.drive.down.Store(false)
	a.flush()
	want := map[string]string{"old.txt": "v3", "new.txt": "n1", "folder/": ""}
	equal(t, "server", server(t, m), want)
	equal(t, "mount", a.tree(), want)
	if got := kinds(history(t, m, "new.txt")); got != "put" {
		t.Errorf("history of new.txt: %s", got)
	}
}

// One commit can move an entry and change it. Only the content at the end of the
// commit is a revision.
func TestMovedAndChangedInOneCommit(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	a.do(a.save("x.txt", "one"))
	b.waitRead("x.txt", "one")
	a.drive.partition(true)
	a.do(a.move("x.txt", "y.txt"))
	a.do(a.save("y.txt", "two"))
	time.Sleep(time.Second)
	a.drive.partition(false)
	a.flush()
	b.waitRead("y.txt", "two")
	for _, r := range []*rig{a, b} {
		r.waitFor("news", func() bool { return r.fs.Seq() == r.seq(m) })
		equal(t, r.name, r.tree(), map[string]string{"y.txt": "two"})
	}
	if h := history(t, m, "y.txt"); h[len(h)-1].Seq != h[len(h)-2].Seq {
		t.Fatalf("the move and the edit went out apart: %s", kinds(h))
	}
}

// A delete elsewhere does not take a folder away that was moved here meanwhile.
func TestFolderMovedWhileDeleted(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	a.do(a.mkdir("d"))
	a.flush()
	b.waitFor("d", func() bool { _, err := b.walk("d"); return err == nil })
	b.drive.partition(true)
	b.do(b.move("d", "e"))
	a.do(a.fs.Rmdir(bg, fsys.Root, "d"))
	a.flush()
	b.drive.partition(false)
	b.waitFor("news", func() bool { return b.fs.Seq() == b.seq(m) })
	b.flush()
	equal(t, "server", server(t, m), map[string]string{"e/": ""})
	equal(t, "bob", b.tree(), map[string]string{"e/": ""})
}

// Deleting a file whose newest version was never seen here deletes only what was.
func TestDeleteOfUnseenVersion(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	a.do(a.save("x", "one"))
	b.waitRead("x", "one")
	b.drive.mu.Lock()
	b.drive.hold = make(chan struct{})
	b.drive.mu.Unlock()
	ino, err := b.walk("x")
	b.do(err)
	b.do(b.fs.Write(bg, ino, []byte("mine"), 0)) // no sign that the save is over
	a.do(a.save("x", "two, from ada"))
	a.flush()
	b.waitFor("news", func() bool { return b.fs.Seq() == b.seq(m) })
	b.do(b.remove("x"))
	b.flush()
	b.waitRead("x", "two, from ada")
	equal(t, "server", server(t, m), map[string]string{"x": "two, from ada"})
}

// A folder made in two places and removed in one keeps what the other has in it.
func TestDeleteWhileAMergeIsOnItsWay(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	a.do(a.save("doc.txt", "1\n2\n3\n4\n5\n6\n7\n"))
	b.waitRead("doc.txt", "1\n2\n3\n4\n5\n6\n7\n")
	a.drive.partition(true)
	a.do(a.save("doc.txt", "ada\n2\n3\n4\n5\n6\n7\n"))
	b.do(b.save("doc.txt", "1\n2\n3\n4\n5\n6\nbob\n"))
	b.flush()
	gate := make(chan struct{})
	a.drive.mu.Lock()
	a.drive.hold = gate
	a.drive.mu.Unlock()
	a.drive.partition(false)
	a.waitFor("the commit", func() bool { return a.drive.held.Load() > 0 })
	a.do(a.remove("doc.txt"))
	a.drive.mu.Lock()
	a.drive.hold = nil
	a.drive.mu.Unlock()
	close(gate)
	a.waitFor("the merge", func() bool { return a.fs.Seq() == 3 })
	a.flush()
	want := map[string]string{"doc.txt": "ada\n2\n3\n4\n5\n6\nbob\n"}
	equal(t, "server", server(t, m), want)
	equal(t, "mount", a.tree(), want)
}

func TestSameFolderRemovedOnce(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	gate := make(chan struct{})
	b.drive.mu.Lock()
	b.drive.hold = gate
	b.drive.mu.Unlock()
	b.do(b.mkdir("d"))
	time.Sleep(300 * time.Millisecond)
	a.do(a.mkdir("d"))
	a.do(a.save("d/x", "from ada"))
	a.flush()
	b.do(b.fs.Rmdir(bg, fsys.Root, "d"))
	b.drive.mu.Lock()
	b.drive.hold = nil
	b.drive.mu.Unlock()
	close(gate)
	b.waitRead("d/x", "from ada")
	b.flush()
	equal(t, "server", server(t, m), map[string]string{"d/": "", "d/x": "from ada"})
}

// A folder can go into a new folder that takes its name.
func TestFolderIntoItsOwnName(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	a.do(a.mkdir("d"))
	a.do(a.save("d/x", "x"))
	a.flush()
	a.do(a.move("d", "tmp"))
	a.do(a.mkdir("d"))
	a.do(a.move("tmp", "d/old"))
	a.flush()
	want := map[string]string{"d/": "", "d/old/": "", "d/old/x": "x"}
	equal(t, "server", server(t, m), want)
	equal(t, "mount", a.tree(), want)
}

// A folder replaces another, and a file of that one goes into it.
func TestFolderTakesPlaceOfItsContent(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	for _, d := range []string{"p", "p/d", "q", "q/d", "q/d/in"} {
		a.do(a.mkdir(d))
	}
	a.do(a.save("p/d/x", "x"))
	a.flush()
	a.do(a.move("p/d/x", "q/d/in/y"))
	pd, err := a.walk("p")
	a.do(err)
	a.do(a.fs.Rmdir(bg, pd, "d"))
	a.do(a.move("q/d", "p/d"))
	a.flush()
	want := map[string]string{"p/": "", "p/d/": "", "p/d/in/": "", "p/d/in/y": "x", "q/": ""}
	equal(t, "server", server(t, m), want)
	equal(t, "mount", a.tree(), want)
}

// An editor saves a file that was deleted and made anew elsewhere since it was read.
func TestSaveOverAnotherFile(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	a.do(a.save("x", "one"))
	b.waitRead("x", "one")
	a.do(a.remove("x"))
	a.flush()
	a.do(a.save("other", "not a word in common"))
	a.do(a.move("other", "x"))
	a.flush()
	b.waitFor("news", func() bool { return b.fs.Seq() == b.seq(m) })
	b.do(b.save("x", "one, edited"))
	b.flush()
	got := server(t, m)
	if len(got) != 2 || got["x"] != "not a word in common" {
		t.Errorf("%q", got)
	}
}

func TestSidecarsAreHidden(t *testing.T) {
	defer func(was bool) { sidecars = was }(sidecars)
	sidecars = true
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	a.do(a.mkdir(".git"))
	for _, p := range []string{"doc", ".git/head", "alone"} {
		dir, name := splitPath(p)
		if p != "alone" {
			a.do(a.save(p, "text"))
		}
		a.do(a.save(strings.TrimPrefix(dir+"/._"+name, "/"), "attributes"))
	}
	equal(t, "mount", a.tree(), map[string]string{"doc": "text", ".git/": "", ".git/head": "text"})
	if got, err := a.read(".git/._head"); got != "attributes" {
		t.Errorf("attributes: %q %v", got, err)
	}
}

func TestChangesDuringCommit(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	a.do(a.save("x.txt", "x1"))
	a.do(a.save("keep.txt", "k1"))
	a.flush()
	gate := make(chan struct{})
	a.drive.mu.Lock()
	a.drive.hold = gate
	a.drive.mu.Unlock()
	a.fs.order.Lock() // so that they go out together
	a.do(a.save("x.txt", "x2"))
	a.do(a.save("fresh.txt", "f1"))
	a.do(a.save("doomed.txt", "d1"))
	a.do(a.save("moving.txt", "m1"))
	time.Sleep(2 * quietSave)
	a.fs.order.Unlock()
	time.Sleep(100 * time.Millisecond)
	a.do(a.save("x.txt", "x3"))
	a.do(a.save("fresh.tmp", "f2"))
	a.do(a.move("fresh.tmp", "fresh.txt"))
	a.do(a.remove("doomed.txt"))
	a.do(a.move("moving.txt", "moved.txt"))
	a.drive.mu.Lock()
	a.drive.hold = nil
	a.drive.mu.Unlock()
	close(gate)
	a.flush()
	want := map[string]string{"x.txt": "x3", "keep.txt": "k1", "fresh.txt": "f2", "moved.txt": "m1"}
	equal(t, "server", server(t, m), want)
	equal(t, "mount", a.tree(), want)
	if got := kinds(history(t, m, "fresh.txt")); got != "put put" {
		t.Errorf("history of fresh.txt: %s", got)
	}
}

func TestHeldDelete(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	b.do(b.mkdir("d"))
	for i := range 30 {
		b.do(b.save(fmt.Sprintf("d/%02d", i), "text"))
	}
	b.flush()
	a.waitFor("the files", func() bool { return len(a.tree()) == 31 })
	for i := range 30 {
		if i == 25 {
			a.waitFor("a held delete", func() bool { return len(a.fs.Status().Held) == 1 })
		}
		a.do(a.remove(fmt.Sprintf("d/%02d", i)))
	}
	if s := a.fs.Status(); s.Held[0].Files != 25 || s.Unsent != 5 {
		t.Fatalf("status while files are deleted: %+v", s)
	}
	if left := a.tree(); len(left) != 1 { // rm would never come to an end
		t.Fatalf("files came back while others were deleted: %v", left)
	}
	a.do(a.fs.Rmdir(bg, fsys.Root, "d"))
	a.waitFor("the files again", func() bool { return len(a.tree()) == 31 })
	s := a.fs.Status()
	if len(s.Held) != 1 || s.Held[0].Files != 30 || s.Unsent != 0 {
		t.Fatalf("status %+v", s)
	}
	owner := m.Open(apitest.Grant{Actor: actor("owner")})
	r, err := apitest.Settle(bg, owner, s.Held[0].ID, true)
	if err != nil || r.Stale > 0 {
		t.Fatalf("approved %+v, %v", r, err)
	}
	a.waitFor("the delete", func() bool { return len(a.tree()) == 0 })
}

// While a delete waits, all later ones do. SQLite undoes the last transaction
// when it finds the journal that it just deleted.
func TestHeldDeleteOfOwnFiles(t *testing.T) {
	t.Parallel()
	for _, approve := range []bool{true, false} {
		t.Run(fmt.Sprint(approve), func(t *testing.T) {
			t.Parallel()
			m := apitest.NewMem("team")
			a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
			for i := range 25 {
				b.do(b.save(fmt.Sprintf("%02d", i), "text"))
			}
			b.flush()
			a.waitFor("the files", func() bool { return len(a.tree()) == 25 })
			for i := range 25 {
				a.do(a.remove(fmt.Sprintf("%02d", i)))
			}
			a.waitFor("the files again", func() bool { return len(a.tree()) == 25 })

			a.do(a.save("db-journal", "one"))
			a.flush()
			a.do(a.remove("db-journal"))
			if left := a.fs.Flush(bg); left > 0 {
				t.Errorf("%d changes left", left)
			}
			time.Sleep(quietHeld + 500*time.Millisecond)
			if _, err := a.walk("db-journal"); err == nil {
				t.Error("the journal came back")
			}
			s := a.fs.Status()
			if len(s.Held) != 1 || s.Held[0].Files != 25 || s.Unsent != 0 {
				t.Fatalf("status %+v", s)
			}
			a.fs.mu.Lock()
			for k, v := range a.fs.vacated {
				v.at = v.at.Add(-time.Minute)
				a.fs.vacated[k] = v
			}
			a.fs.mu.Unlock()
			a.do(a.save("db-journal", "again"))
			a.flush()
			if got := server(t, m)["db-journal"]; got != "again" {
				t.Errorf("the server has %q", got)
			}
			a.do(a.remove("db-journal"))
			a.flush()
			owner := m.Open(apitest.Grant{Actor: actor("owner")})
			if _, err := apitest.Settle(bg, owner, s.Held[0].ID, approve); err != nil {
				t.Fatal(err)
			}
			a.fs.checkHeld(bg)
			if approve {
				a.waitFor("the delete", func() bool { return len(a.tree()) == 0 && len(server(t, m)) == 0 })
				return
			}
			a.waitFor("the files", func() bool { return len(a.tree()) == 25 })

			a.do(a.save("db-journal", "two"))
			a.flush()
			equal(t, "server", server(t, m), a.tree())
		})
	}
}

func TestFolderDeletedWhileInUse(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	a.do(a.mkdir("p"))
	a.do(a.mkdir("p/q"))
	a.do(a.save("p/q/doc", "doc"))
	a.do(a.save("p/other", "other"))
	b.waitRead("p/q/doc", "doc")
	b.waitRead("p/other", "other")
	b.drive.partition(true)
	b.do(b.save("p/q/doc", "doc, edited"))
	b.do(b.save("p/new", "new"))
	b.do(b.move("p/other", "saved"))
	a.do(a.remove("p/q/doc"))
	a.do(a.remove("p/other"))
	pq, _ := a.walk("p")
	a.do(a.fs.Rmdir(bg, pq, "q"))
	a.do(a.fs.Rmdir(bg, fsys.Root, "p"))
	a.flush()
	b.drive.partition(false)
	b.flush()
	want := map[string]string{"p/": "", "p/q/": "", "p/q/doc": "doc, edited", "p/new": "new", "saved": "other"}
	b.waitFor("rest", func() bool { return b.fs.Seq() == b.seq(m) && b.fs.Status().Unsent == 0 })
	equal(t, "server", server(t, m), want)
	equal(t, "bob", b.tree(), want)
	a.waitFor("news", func() bool { return a.fs.Seq() == a.seq(m) })
	equal(t, "ada", a.tree(), want)
}

func TestReadsOnlyWhatItNeeds(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	d := m.Open(apitest.Grant{Actor: actor("ada")})
	data := make([]byte, 40<<20)
	rng := rand.New(rand.NewPCG(3, 4))
	for i := range data {
		data[i] = byte(rng.Uint32())
	}
	content, err := api.Upload(bg, d, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Commit(bg, api.CommitRequest{Key: "k", Ops: []api.Op{{Kind: api.OpPut, Path: "film", Content: content}}}); err != nil {
		t.Fatal(err)
	}
	a := newRig(t, m, "ada")
	ino, err := a.walk("film")
	a.do(err)
	buf := make([]byte, 128<<10)
	for off := int64(21 << 20); off < 22<<20; off += int64(len(buf)) {
		if _, _, err := a.fs.Read(bg, ino, buf, off); err != nil || !bytes.Equal(buf, data[off:off+int64(len(buf))]) {
			t.Fatalf("wrong bytes at %d (%v)", off, err)
		}
	}
	time.Sleep(50 * time.Millisecond)
	if got := a.drive.bytes.Load(); got > 12<<20 {
		t.Errorf("fetched %d MiB for 1 MiB", got>>20)
	}
	// One changed byte sends one block.
	a.do(a.fs.Write(bg, ino, []byte{1}, 30<<20))
	a.flush()
	data[30<<20] = 1
	if server(t, m)["film"] != string(data) {
		t.Error("the edit went wrong")
	}
	if got := a.drive.bytes.Load(); got > 16<<20 {
		t.Errorf("fetched %d MiB for an edit of one byte", got>>20)
	}
}

func TestReadOnlyAndPrefix(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	a.do(a.mkdir("in"))
	a.do(a.mkdir("in/sub"))
	a.do(a.save("in/sub/x", "x"))
	a.do(a.save("out", "secret"))
	a.flush()
	open := func(name string, g apitest.Grant) *rig {
		r := &rig{t: t, name: name, dir: filepath.Join(t.TempDir(), name), drive: &flaky{Drive: m.Open(g)}}
		r.open()
		t.Cleanup(func() { r.fs.Close() })
		return r
	}
	v := open("viewer", apitest.Grant{Actor: actor("viewer"), ReadOnly: true})
	if err := v.save("in/sub/x", "y"); !errors.Is(err, syscall.EROFS) {
		t.Errorf("a viewer wrote: %v", err)
	}
	if err := v.remove("out"); !errors.Is(err, syscall.EROFS) {
		t.Errorf("a viewer deleted: %v", err)
	}
	s := open("scoped", apitest.Grant{Actor: actor("scoped"), Prefix: "in"})
	equal(t, "scoped", s.tree(), map[string]string{"sub/": "", "sub/x": "x"})
	s.do(s.save("sub/y", "y"))
	s.do(s.move("sub/x", "z"))
	s.flush()
	a.waitRead("in/z", "x")
	a.waitRead("in/sub/y", "y")
	a.do(a.save("in/new", "n"))
	s.waitRead("new", "n")
}

func TestBadNames(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows shows no drive as a folder")
	}
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	if err := a.save(strings.Repeat("n", 256), ""); !errors.Is(err, syscall.ENAMETOOLONG) {
		t.Errorf("long name: %v", err)
	}
	a.do(a.save("Icon\r", "finder")) // stays here
	a.do(a.save("Café.md", "nfd"))
	a.flush()
	equal(t, "server", server(t, m), map[string]string{"Café.md": "nfd"})
	if got, err := a.read("Café.md"); got != "nfd" {
		t.Errorf("read by NFC name: %q %v", got, err)
	}
	if _, err := a.fs.Symlink(bg, fsys.Root, "link", "/etc"); err != nil {
		t.Errorf("symlink: %v", err)
	}
	if a.fs.Status().Unsent != 0 {
		t.Error("a link was queued")
	}
}

// slowPut answers the first uploads of blocks only when told to.
type slowPut struct {
	api.Drive
	once          sync.Once
	started, goOn chan struct{}
}

func (s *slowPut) PutBlock(ctx context.Context, h string, data []byte) error {
	s.once.Do(func() { close(s.started) })
	<-s.goOn
	return s.Drive.PutBlock(ctx, h, data)
}

func TestRewriteDuringUpload(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	slow := &slowPut{Drive: m.Open(apitest.Grant{Actor: actor("ada")}), started: make(chan struct{}), goOn: make(chan struct{})}
	a := &rig{t: t, name: "ada", dir: t.TempDir(), drive: &flaky{name: "ada", Drive: slow}}
	a.open()
	defer a.fs.Close()
	block := func(c string) string { return strings.Repeat(c, api.BlockSize) }
	a.do(a.save("big", block("a")+block("b")))
	<-slow.started
	a.do(a.save("big", block("c")+block("d")))
	close(slow.goOn)
	a.flush()
	if got := server(t, m)["big"]; got != block("c")+block("d") {
		t.Fatalf("the server has %q and %q", got[:1], got[api.BlockSize:][:1])
	}
}

func TestCrashAfterWrite(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	a.do(a.save("old", "old text"))
	a.flush()
	a.drive.partition(true)
	at, err := a.fs.Create(bg, fsys.Root, "new", 0o644, false)
	a.do(err)
	a.do(a.fs.Write(bg, at.Ino, []byte("answered"), 0))
	a.do(a.move("old", "moved"))
	ino, err := a.walk("moved")
	a.do(err)
	a.do(a.fs.Write(bg, ino, []byte("new"), 0))
	a.crash()
	a.open()
	a.drive.partition(false)
	a.flush()
	want := map[string]string{"new": "answered", "moved": "new text"}
	equal(t, "mount", a.tree(), want)
	equal(t, "server", server(t, m), want)
}

func (r *rig) evict() {
	r.fs.mu.Lock()
	r.fs.opt.Cache = 1
	r.fs.mu.Unlock()
	r.fs.clean(time.Now())
}

// A journal commit may remove the previous backing file after another
// write has already started using a new one for the very same inode.
func TestDataFileRecreation(t *testing.T) {
	c := newFiles(t.TempDir())
	defer c.close()
	create := func(text string) string {
		t.Helper()
		f, release, err := c.create("1001")
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		if _, err := f.WriteAt([]byte(text), 0); err != nil {
			t.Fatal(err)
		}
		return filepath.Base(f.Name())
	}
	old := create("old")
	next := create("new")
	c.remove(old)
	c.close() // Reopen from disk, even if the new file was still cached.
	f, release, err := c.open(next)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var buf [3]byte
	if _, err := f.ReadAt(buf[:], 0); err != nil || string(buf[:]) != "new" {
		t.Fatalf("after cleanup: %q, %v", buf, err)
	}
}

func TestWriteWhileLocalBytesGoAway(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	a.do(a.save("f", "hello world"))
	a.flush()
	a.evict()
	ino, err := a.walk("f")
	a.do(err)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	defer wg.Wait()
	defer close(stop)
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					a.fs.clean(time.Now())
				}
			}
		})
	}
	for i := range 60 {
		first := string(rune('A' + i%26))
		a.do(a.fs.Write(bg, ino, []byte(first), 0))
		if got, err := a.read("f"); got != first+"ello world" {
			t.Fatalf("round %d: %q %v", i, got, err)
		}
		a.flush()
	}
}

func TestCrashInRenameFromLocalName(t *testing.T) {
	t.Parallel()
	a := newRig(t, apitest.NewMem("team"), "ada")
	a.do(a.save(".env", "work"))
	a.fs.journal.db.Close() // nothing gets on disk any more
	a.move(".env", "config")
	a.fs.shut()
	a.open()
	first, _ := a.read(".env")
	second, _ := a.read("config")
	if first != "work" && second != "work" {
		t.Fatalf("the content is at neither name: %q", a.tree())
	}
	a.do(a.move(".env", "config"))
	equal(t, "mount", a.tree(), map[string]string{"config": "work"})
}

// Programs like echo >> do not notice an error that comes when a file is
// closed, so a change has to work without the content it is made to.
func TestAppendToUnreadFileOffline(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	b := newRig(t, m, "bob")
	b.do(b.save("log.txt", "one\nmore\nlast\n"))
	b.flush()
	a := newRig(t, m, "ada")
	a.drive.partition(true)
	ino, err := a.walk("log.txt")
	a.do(err)
	a.do(a.fs.Write(bg, ino, []byte("two\n"), 14))
	a.do(a.fs.Sync(bg, ino))
	if got, err := a.read("log.txt"); err == nil {
		t.Errorf("read %q without the server", got)
	}
	if s := a.fs.Status(); s.Unsent != 1 {
		t.Errorf("%+v", s)
	}
	a.crash()
	a.open()
	a.do(a.fs.Write(bg, ino, []byte("three\n"), 18))
	b.do(b.save("log.txt", "zero\nmore\nlast\n"))
	b.flush()
	a.drive.partition(false)
	a.flush()
	equal(t, "server", server(t, m), map[string]string{"log.txt": "zero\nmore\nlast\ntwo\nthree\n"})
	equal(t, "mount", a.tree(), server(t, m))
}

// Random changes of a file that is only on the server, which comes and goes.
func TestChangesWithoutTheRest(t *testing.T) {
	t.Parallel()
	for seed := range uint64(30) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewPCG(seed, 7))
			m := apitest.NewMem("team")
			b := newRig(t, m, "bob")
			model := make([]byte, 1+rng.IntN(2*api.BlockSize+api.BlockSize/2))
			for i := range model {
				model[i] = byte(i*7+i>>12) | 1
			}
			b.do(b.save("f", string(model)))
			b.flush()
			a := newRig(t, m, "ada")
			ino, err := a.walk("f")
			a.do(err)
			place := func() int64 {
				at := int64(rng.IntN(4)) * api.BlockSize
				if rng.IntN(2) == 0 {
					at = int64(len(model))
				}
				return max(0, at+int64(rng.IntN(21)-10))
			}
			for step := range 15 {
				a.drive.partition(rng.IntN(12) > 0)
				switch rng.IntN(5) {
				case 0:
					size := place()
					_, err := a.fs.Setattr(bg, ino, fsys.SetAttr{Size: &size})
					a.do(err)
					model = append(model, make([]byte, max(0, size-int64(len(model))))...)[:size]
				case 1:
					a.crash()
					a.open()
				default:
					p := bytes.Repeat([]byte{byte(100 + step)}, 1+rng.IntN(12))
					off := place()
					a.do(a.fs.Write(bg, ino, p, off))
					model = append(model, make([]byte, max(0, off+int64(len(p))-int64(len(model))))...)
					copy(model[off:], p)
				}
				if !a.drive.down.Load() {
					if got, err := a.read("f"); got != string(model) {
						t.Fatalf("step %d: %v, %s", step, err, differ(got, string(model)))
					}
				}
			}
			a.drive.partition(false)
			a.flush()
			if got := server(t, m)["f"]; got != string(model) {
				t.Fatalf("server: %s", differ(got, string(model)))
			}
		})
	}
}

func differ(got, want string) string {
	for i := range min(len(got), len(want)) {
		if got[i] != want[i] {
			return fmt.Sprintf("byte %d is %d, want %d; %d bytes, want %d", i, got[i], want[i], len(got), len(want))
		}
	}
	return fmt.Sprintf("%d bytes, want %d", len(got), len(want))
}

// lag is a drive whose uploads take as long as over a real network.
type lag struct{ api.Drive }

func (d lag) PutBlock(ctx context.Context, h string, data []byte) error {
	time.Sleep(50 * time.Millisecond)
	return d.Drive.PutBlock(ctx, h, data)
}

func (r *rig) age(ino fsys.Ino) {
	r.fs.mu.Lock()
	if n := r.fs.nodes[ino]; n != nil {
		n.since = time.Now().Add(-time.Hour)
	}
	r.fs.mu.Unlock()
	nudge(r.fs.wake)
}

// appendForever writes a line every interval until stop is called, and returns the count.
func (r *rig) appendForever(ino fsys.Ino, off int64, every time.Duration) (stop func() int) {
	quit, done := make(chan struct{}), make(chan int)
	go func() {
		n := 0
		for {
			select {
			case <-quit:
				done <- n
				return
			case <-time.After(every):
			}
			line := []byte(fmt.Sprintf("line %06d\n", n))
			if err := r.fs.Write(bg, ino, line, off); err != nil {
				r.t.Error(err)
			}
			off += int64(len(line))
			n++
		}
	}()
	return func() int { close(quit); return <-done }
}

func TestLargeFileWrittenAllTheTime(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := &rig{t: t, name: "ada", dir: t.TempDir()}
	a.drive = &flaky{name: "ada", Drive: lag{m.Open(apitest.Grant{Actor: actor("ada")})}}
	a.open()
	defer a.fs.Close()
	start := strings.Repeat("x", 200<<10)
	a.do(a.save("log", start))
	a.flush()
	ino, err := a.walk("log")
	a.do(err)
	a.do(a.fs.Open(bg, ino, true))
	stop := a.appendForever(ino, int64(len(start)), 10*time.Millisecond)
	time.Sleep(100 * time.Millisecond)
	a.age(ino) // as after maxOpen: "goes out as it is"
	time.Sleep(6 * time.Second)
	got := len(server(t, m)["log"]) - len(start)
	lines := stop()
	if got <= 0 {
		t.Fatalf("after 6s past maxOpen and %d appended lines the server has %d new bytes", lines, got)
	}
}

func TestMaxOpenNeverStartsOver(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := &rig{t: t, name: "ada", dir: t.TempDir()}
	a.drive = &flaky{name: "ada", Drive: slow{m.Open(apitest.Grant{Actor: actor("ada")})}}
	a.open()
	defer a.fs.Close()
	var commits atomic.Int64
	a.drive.ops = func(api.CommitRequest) { commits.Add(1) }
	a.do(a.save("notes", "start\n"))
	a.flush()
	ino, err := a.walk("notes")
	a.do(err)
	a.do(a.fs.Open(bg, ino, true))
	stop := a.appendForever(ino, 6, 20*time.Millisecond)
	time.Sleep(100 * time.Millisecond)
	before := commits.Load()
	a.age(ino) // ten minutes of writing have passed, once
	time.Sleep(3 * time.Second)
	sent := commits.Load() - before
	lines := stop()
	if sent > 3 {
		t.Fatalf("%d versions sent in 3s for %d writes; since is not reset after a send", sent, lines)
	}
}

func TestHardLinkLeaksLocalFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows shows no drive as a folder")
	}
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	a.do(a.save(".env", "public"))
	env, err := a.walk(".env")
	a.do(err)
	_, err = a.fs.Link(bg, env, fsys.Root, ".env.backup")
	a.do(err)
	a.do(a.move(".env.backup", "shared"))
	a.flush()
	env, err = a.walk(".env")
	a.do(err)
	a.do(a.fs.Write(bg, env, []byte("SECRET"), 0))
	a.flush()
	got, _ := a.read("shared")
	if srv := server(t, m); got != "public" || srv["shared"] != "public" {
		t.Fatalf("after writing to .env, shared reads %q and the server has %q", got, srv["shared"])
	}
}

func TestCrashInBringInSharesBytes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows shows no drive as a folder")
	}
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	a.do(a.save(".env", "public"))
	a.flush()
	// Only the rename should be able to trigger the next journal callback.
	old := a.fs
	old.cancel()
	old.wg.Wait()
	a.do(old.journal.flush(false))

	// Stop after the rename commits and before bringIn removes .env.
	reached, release := make(chan struct{}), make(chan struct{})
	old.journal.then(func() { close(reached); <-release })
	done := make(chan error, 1)
	go func() { done <- old.Rename(bg, fsys.Root, ".env", fsys.Root, "config", false) }()
	select {
	case <-reached:
	case err := <-done:
		close(release)
		t.Fatalf("rename returned before the crash point: %v", err)
	}
	// Let the old process finish only after the reopened FS has closed.
	defer func() {
		close(release)
		err := <-done
		a.crash()
		a.do(err)
	}()
	a.drive.partition(true)
	a.do(old.lock.Close())
	if paths, err := Waiting(a.dir); err != nil || !slices.Equal(paths, []string{"config"}) {
		t.Fatalf("pending at crash: %q, %v; want only config", paths, err)
	}
	b := &rig{t: t, name: "ada", dir: a.dir, drive: &flaky{name: "ada2", Drive: m.Open(apitest.Grant{Actor: actor("ada")})}}
	b.open()
	defer b.fs.Close()
	b.flush()
	equal(t, "after the crash", b.tree(), map[string]string{".env": "public", "config": "public"})
	b.do(b.save(".env", "SECRET"))
	b.flush()
	got, err := b.read("config")
	b.do(err)
	ino, err := b.walk("config")
	b.do(err)
	b.do(b.fs.Write(bg, ino, []byte("!"), int64(len(got))))
	b.flush()
	if srv := server(t, m)["config"]; got != "public" || srv != "public!" {
		t.Fatalf("after writing to .env, config reads %q and the server has %q", got, srv)
	}
}

func TestRecreateDuringRenameGoesToShared(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	a.do(a.save(".env", "public"))
	a.flush()
	reached, release := make(chan struct{}), make(chan struct{})
	a.fs.mu.Lock()
	a.fs.journal.then(func() { close(reached); <-release })
	a.fs.mu.Unlock()
	done := make(chan error)
	go func() { done <- a.move(".env", "config") }()
	<-reached
	made := make(chan error)
	go func() {
		_, err := a.fs.Create(bg, fsys.Root, ".env", 0o600, true)
		made <- err
	}()
	time.Sleep(50 * time.Millisecond)
	close(release)
	a.do(<-done)
	a.do(<-made)
}

func TestSharedToLocalNameOffline(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	a.do(a.save("settings", "the only copy"))
	a.flush()
	b := newRig(t, m, "bob")
	b.do(b.move("settings", ".env"))
	b.flush()
	b.drive.partition(true)
	got, err := b.read(".env")
	if got != "the only copy" {
		t.Fatalf(".env is local-only and the server no longer lists it, but reading it offline gives %q, %v", got, err)
	}
}

func TestHandleAfterOutAndBack(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	a.do(a.save("a", "text"))
	a.flush()
	a.do(a.mkdir("node_modules"))
	ino, err := a.walk("a")
	a.do(err)
	a.do(a.move("a", "node_modules/a"))
	if _, err := a.fs.Getattr(bg, ino); err != nil {
		t.Fatalf("handle after one move: %v", err)
	}
	a.do(a.move("node_modules/a", "a"))
	if _, err := a.fs.Getattr(bg, ino); err != nil {
		t.Fatalf("handle after moving out and back: %v", err)
	}
	a.flush()
	// A program that kept the file open goes on writing.
	err = a.fs.Write(bg, ino, []byte("TEXT"), 0)
	a.flush()
	if got, _ := a.read("a"); err != nil || got != "TEXT" {
		t.Fatalf("write through the handle: %v, the file reads %q", err, got)
	}
	if srv := server(t, m)["a"]; srv != "TEXT" {
		t.Fatalf("the write through the handle was answered and the mount reads TEXT, the server has %q", srv)
	}
}

// slow is a server that takes as long to answer as over a real network.
type slow struct{ api.Drive }

func (d slow) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	time.Sleep(50 * time.Millisecond)
	return d.Drive.Commit(ctx, req)
}

// quota refuses what a full drive refuses: the whole commit, with op 0.
type quota struct{ api.Drive }

func (d quota) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	for _, op := range req.Ops {
		if op.Content != nil && op.Content.Size > 1000 {
			return api.CommitResult{}, api.Errorf(api.CodeFull, "This drive is full.")
		}
	}
	return d.Drive.Commit(ctx, req)
}

func TestFullDriveBlocksRenames(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := &rig{t: t, name: "ada", dir: t.TempDir()}
	a.drive = &flaky{name: "ada", Drive: quota{m.Open(apitest.Grant{Actor: actor("ada")})}}
	a.open()
	defer a.fs.Close()
	a.do(a.save("old", "text"))
	a.flush()
	a.drive.partition(true)
	a.do(a.save("big", strings.Repeat("x", 2000)))
	a.do(a.move("old", "new"))
	a.do(a.save("small", "fits"))
	a.drive.partition(false)
	for range 4 { // four times the minute it waits
		ctx, cancel := context.WithTimeout(bg, 3*time.Second)
		a.fs.Flush(ctx)
		cancel()
		a.fs.mu.Lock()
		for _, n := range a.fs.dirty {
			n.retry = time.Time{}
		}
		a.fs.mu.Unlock()
		nudge(a.fs.wake)
		time.Sleep(200 * time.Millisecond)
	}
	srv := server(t, m)
	if srv["small"] != "fits" || srv["new"] != "text" {
		t.Fatalf("one file too big for the drive holds back the rest: %q, unsent %v", srv, a.fs.Status().UnsentPaths)
	}
}

// Two computers, each appending a dated line to one log every 200ms, as echo >> does.
func TestTwoAppenders(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	a.do(a.save("log.txt", "2026-12-25 09:00:00 start\n"))
	a.flush()
	b.waitRead("log.txt", "2026-12-25 09:00:00 start\n")
	var acked []string
	for i := range 20 {
		for _, r := range []*rig{a, b} {
			line := fmt.Sprintf("2026-12-25 10:%02d:00 %s-%03d\n", i, r.name, i)
			ino, err := r.walk("log.txt")
			r.do(err)
			r.do(r.fs.Open(bg, ino, true))
			at, err := r.fs.Getattr(bg, ino)
			r.do(err)
			r.do(r.fs.Write(bg, ino, []byte(line), at.Size))
			r.do(r.fs.Sync(bg, ino))
			r.fs.Release(bg, ino, true)
			acked = append(acked, line)
			time.Sleep(100 * time.Millisecond)
		}
	}
	a.flush()
	b.flush()
	srv := server(t, m)
	for _, line := range acked {
		if !strings.Contains(srv["log.txt"], line) {
			t.Errorf("%q is not in the file", line)
		}
	}
	if len(srv) != 1 {
		t.Errorf("there are copies: %d files", len(srv))
	}
}

// Each of two folders was moved into the other, and the name of one is taken.
func TestFoldersMovedIntoEachOther(t *testing.T) {
	t.Parallel()
	for _, taken := range []string{"file", "folder"} {
		t.Run(taken, func(t *testing.T) {
			m := apitest.NewMem("team")
			a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
			a.do(a.mkdir("d3"))
			a.do(a.mkdir("d0"))
			a.do(a.save("d3/x", "x"))
			a.do(a.save("d0/y", "y"))
			a.flush()
			b.waitRead("d0/y", "y")
			a.drive.partition(true)
			a.do(a.save("note", "ada"))
			b.do(b.save("note", "bob"))
			a.do(a.move("d3", "d0/d0"))
			if taken == "file" {
				a.do(a.save("d3", "new"))
			} else {
				a.do(a.mkdir("d3"))
				a.do(a.save("d3/z", "z"))
			}
			b.do(b.move("d0", "d3/d3"))
			b.flush()
			a.waitFor("offline", func() bool { return a.fs.Status().State != Connected })
			a.drive.partition(false)
			a.flush()
			for path := range server(t, m) {
				if strings.Contains(path, swapName) {
					t.Errorf("%s was left behind", path)
				}
			}
			equal(t, "ada", a.tree(), server(t, m))
		})
	}
}

// While edits wait offline, others delete the file and make another one of
// that name. The last edit brings the first file back.
func TestEditOfReplacedFile(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b, c := newRig(t, m, "ada"), newRig(t, m, "bob"), newRig(t, m, "cyd")
	a.do(a.save("f", "one"))
	a.flush()
	b.waitRead("f", "one")
	c.waitRead("f", "one")
	for _, r := range []*rig{a, c} {
		r.drive.partition(true)
		r.do(r.save("f", r.name))
		r.waitFor("offline", func() bool { return r.fs.Status().State != Connected })
	}
	b.do(b.remove("f"))
	b.flush()
	b.do(b.save("f", "bob"))
	b.flush()
	a.drive.partition(false)
	a.flush()
	b.do(b.move("f", "g"))
	b.flush()
	c.drive.partition(false)
	c.flush()
	want := server(t, m)
	if len(want) != 3 {
		t.Errorf("the server has %q", want)
	}
	a.waitFor("news", func() bool { a.fs.mu.Lock(); defer a.fs.mu.Unlock(); return a.fs.seq == a.seq(m) })
	equal(t, "ada", a.tree(), want)
}

func TestListInPages(t *testing.T) {
	t.Parallel()
	a := newRig(t, apitest.NewMem("team"), "ada")
	var want []string
	for i := range 5 {
		a.do(a.save(fmt.Sprintf("f%d", i), ""))
		a.do(a.save(fmt.Sprintf(".env.%d", i), ""))
		want = append(want, fmt.Sprintf(".env.%d", i), fmt.Sprintf("f%d", i))
	}
	slices.Sort(want)
	for limit := 1; limit <= 11; limit++ {
		var got []string
		after := uint64(fsys.FirstCookie - 1)
		for end := false; !end && len(got) < 20; {
			list, last, err := a.fs.Readdir(bg, fsys.Root, after, limit)
			a.do(err)
			for _, e := range list {
				got, after = append(got, e.Name), e.Cookie
			}
			end = last
		}
		if slices.Sort(got); !slices.Equal(got, want) {
			t.Errorf("%d at a time: %q", limit, got)
		}
	}
}

// A program that has read the newest content writes in place; the write must land where asked.
func TestWriteInPlaceAfterReading(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	a.do(a.save("log", "aaaa\n"))
	a.flush()
	b.waitRead("log", "aaaa\n")
	ino, err := a.walk("log")
	a.do(err)
	b.do(b.save("log", "aaaa\nbbbbbbbbbb\n"))
	b.flush()
	a.waitFor("news", func() bool { at, _ := a.fs.Getattr(bg, ino); return at.Size == 16 })
	a.do(a.fs.Write(bg, ino, []byte("cc\n"), 5)) // echo >> from the old end: moved to 16, as meant
	a.flush()
	time.Sleep(slipTime + 100*time.Millisecond)
	got, err := a.readIno(ino) // now the program knows the whole file
	a.do(err)
	if got != "aaaa\nbbbbbbbbbb\ncc\n" {
		t.Fatalf("setup: %q", got)
	}
	a.do(a.fs.Write(bg, ino, []byte("XX"), 8)) // change two bytes in the middle
	a.flush()
	got, _ = a.readIno(ino)
	want := "aaaa\nbbbXXbbbbb\ncc\n"
	if got != want {
		t.Fatalf("write at offset 8 after reading: file is %q, want %q (server %q)", got, want, server(t, m)["log"])
	}
}

type spy struct {
	api.Drive
	on    atomic.Bool
	once  sync.Once
	reach chan struct{}
	free  chan struct{}
	mu    sync.Mutex
	saw   []byte
}

func (s *spy) PutBlock(ctx context.Context, h string, data []byte) error {
	if s.on.Load() {
		s.once.Do(func() { close(s.reach); <-s.free })
	}
	s.mu.Lock()
	s.saw = append(s.saw, data...)
	s.mu.Unlock()
	return s.Drive.PutBlock(ctx, h, data)
}

// A large file is renamed to .env while it uploads; what is then written to .env stays here.
func TestUploadStopsAtLocalName(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	s := &spy{Drive: m.Open(apitest.Grant{Actor: actor("ada")}), reach: make(chan struct{}), free: make(chan struct{})}
	a := &rig{t: t, name: "ada", dir: t.TempDir()}
	a.drive = &flaky{name: "ada", Drive: s}
	a.open()
	defer a.fs.Close()
	s.on.Store(true)
	big := strings.Repeat("x", 9*api.BlockSize+100) // more than one group of blocks
	a.do(a.save("draft", big))
	ino, err := a.walk("draft")
	a.do(err)
	select {
	case <-s.reach:
	case <-time.After(20 * time.Second):
		t.Fatal("no upload")
	}
	a.do(a.move("draft", ".env"))
	a.do(a.fs.Write(bg, ino, []byte("PASSWORD=hunter2"), 9*api.BlockSize))
	close(s.free)
	a.flush()
	time.Sleep(2 * time.Second)
	s.mu.Lock()
	defer s.mu.Unlock()
	if bytes.Contains(s.saw, []byte("PASSWORD=hunter2")) {
		t.Fatalf("text written to .env was uploaded to the server (server files: %d)", len(server(t, m)))
	}
}

type hook struct {
	api.Drive
	armed atomic.Bool
	do    func()
}

func (h *hook) ReadBlock(ctx context.Context, hash string, off, n int64) (io.ReadCloser, error) {
	if h.armed.CompareAndSwap(true, false) {
		h.do()
	}
	return h.Drive.ReadBlock(ctx, hash, off, n)
}

// A small synced file is renamed to .env and filled with a secret while the
// pusher is still collecting content for the commit that was planned before.
func TestPlannedSaveStopsAtLocalName(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	b := newRig(t, m, "bob")
	b.do(b.save("first", "0123456789\n"))
	b.flush()
	h := &hook{Drive: m.Open(apitest.Grant{Actor: actor("ada")})}
	a := &rig{t: t, name: "ada", dir: t.TempDir()}
	a.drive = &flaky{name: "ada", Drive: h}
	a.open()
	defer a.fs.Close()
	a.do(a.save("config", "public"))
	a.flush()
	var sent []string
	var mu sync.Mutex
	a.drive.ops = func(req api.CommitRequest) {
		mu.Lock()
		defer mu.Unlock()
		for _, op := range req.Ops {
			if op.Content != nil {
				sent = append(sent, string(op.Content.Inline))
			}
		}
	}
	first, err := a.walk("first")
	a.do(err)
	config, err := a.walk("config")
	a.do(err)
	a.drive.partition(true)
	a.do(a.fs.Write(bg, first, []byte("ab"), 2)) // its block is not here: sent after a fetch
	time.Sleep(20 * time.Millisecond)
	a.do(a.fs.Write(bg, config, []byte("public2"), 0))
	h.do = func() {
		a.do(a.move("config", ".env"))
		a.do(a.fs.Write(bg, config, []byte("PASSWORD=hunter2"), 0))
	}
	h.armed.Store(true)
	a.drive.partition(false)
	a.flush()
	if h.armed.Load() {
		t.Fatal("setup: no fetch")
	}
	mu.Lock()
	defer mu.Unlock()
	for _, s := range sent {
		if strings.Contains(s, "hunter2") {
			t.Fatalf("content of .env was committed: %q", sent)
		}
	}
}

// A new file is renamed to .env while its first commit, which ends in a conflict copy, is on its way.
func TestConflictCopyLeavesLocalName(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	hold := make(chan struct{})
	a.drive.mu.Lock()
	a.drive.hold = hold
	a.drive.mu.Unlock()
	a.do(a.save("cfg", "ada"))
	ino, err := a.walk("cfg")
	a.do(err)
	a.waitFor("a commit", func() bool { return a.drive.held.Load() > 0 })
	b.do(b.save("cfg", "bob"))
	b.flush()
	a.do(a.move("cfg", ".env"))
	a.drive.mu.Lock()
	a.drive.hold = nil
	a.drive.mu.Unlock()
	close(hold)
	a.flush()
	time.Sleep(time.Second)
	_, envErr := a.walk(".env")
	a.do(a.fs.Write(bg, ino, []byte("PASSWORD=hunter2"), 0)) // the program that has .env open
	a.flush()
	srv := server(t, m)
	for p, v := range srv {
		if strings.Contains(v, "hunter2") {
			t.Fatalf(".env lookup: %v; the server has %q = %q; mount %q", envErr, p, v, a.tree())
		}
	}
	if envErr != nil {
		t.Fatalf(".env is gone: %q server %q", a.tree(), srv)
	}
}

// A refused delete must stay refused when the computer restarts before it heard of it.
func TestRefusedDeleteStaysRefused(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	for i := range 100 {
		a.do(a.save(fmt.Sprintf("f%03d", i), "text"))
	}
	a.flush()
	aged(m)
	for i := range 18 {
		a.do(a.remove(fmt.Sprintf("f%03d", i)))
	}
	a.flush()
	for i := 18; i < 22; i++ {
		a.do(a.remove(fmt.Sprintf("f%03d", i)))
	}
	a.waitFor("a held delete", func() bool { return len(a.fs.Status().Held) == 1 })
	id := a.fs.Status().Held[0].ID
	a.do(a.fs.Close())
	a.fs = nil
	owner := m.Open(apitest.Grant{Actor: actor("owner")})
	if _, err := apitest.Settle(bg, owner, id, false); err != nil {
		t.Fatal(err)
	}
	if n := len(server(t, m)); n != 82 {
		t.Fatalf("setup: %d", n)
	}
	a.open()
	a.flush()
	if n := len(server(t, m)); n != 82 {
		t.Fatalf("the person refused to delete 4 files; after a restart the server has %d files, want 82", n)
	}
}

// While a delete of own files waits, saving by rename to one of those names must still sync.
func TestSaveOverHeldName(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	for i := range 25 {
		a.do(a.save(fmt.Sprintf("f%02d", i), "old"))
	}
	a.flush()
	aged(m)
	for i := range 25 {
		a.do(a.remove(fmt.Sprintf("f%02d", i)))
	}
	a.waitFor("a held delete", func() bool { return len(a.fs.Status().Held) == 1 })
	a.do(a.save("f00.tmp", "new work"))
	a.flush()
	a.do(a.move("f00.tmp", "f00"))
	ctx, cancel := context.WithTimeout(bg, 8*time.Second)
	defer cancel()
	left := a.fs.Flush(ctx)
	if got := server(t, m)["f00"]; got != "new work" {
		s := a.fs.Status()
		t.Fatalf("server f00 = %q, f00.tmp = %q, %d unsent %v, problems %+v", got, server(t, m)["f00.tmp"], left, s.UnsentPaths, s.Problems)
	}
}

// shared -> .env, then back to a shared name at once, before the content was fetched.
func TestLocalNameAndBack(t *testing.T) {
	t.Parallel()
	for _, size := range []int{100, 100 << 10} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			m := apitest.NewMem("team")
			b := newRig(t, m, "bob")
			text := strings.Repeat("z", size)
			b.do(b.save("f", text))
			b.flush()
			a := newRig(t, m, "ada")
			a.do(a.move("f", ".env"))
			a.do(a.move(".env", "g"))
			a.flush()
			if got := server(t, m)["g"]; got != text {
				t.Fatalf("server g has %d bytes: %+v", len(got), a.fs.Status())
			}
		})
	}
}

// shared -> .env, then a new file at the old name: the .env content must still be here offline.
func TestLocalNameKeepsContent(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	b := newRig(t, m, "bob")
	b.do(b.save("settings", "the only copy"))
	b.flush()
	a := newRig(t, m, "ada")
	a.do(a.move("settings", ".env"))
	a.do(a.save("settings", "template"))
	a.flush()
	a.drive.partition(true)
	got, err := a.read(".env")
	if got != "the only copy" {
		t.Fatalf("reading .env offline: %q, %v; server %q", got, err, server(t, m))
	}
}

// Building again while the delete of the last build waits.
func TestFolderOverHeldFolder(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"mkdir", "rename", "synced"} {
		for _, approve := range []bool{true, false} {
			t.Run(fmt.Sprint(how, approve), func(t *testing.T) {
				t.Parallel()
				m := apitest.NewMem("team")
				a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
				build := func(dir, text string, count int) {
					a.do(a.mkdir(dir))
					a.do(a.mkdir(dir + "/sub"))
					for i := range count {
						a.do(a.save(fmt.Sprintf("%s/%02d", dir, i), text))
						a.do(a.save(fmt.Sprintf("%s/sub/%02d", dir, i), text))
					}
				}
				build("dist", "old", 20)
				a.flush()
				aged(m)
				for i := range 20 {
					a.do(a.remove(fmt.Sprintf("dist/%02d", i)))
					a.do(a.remove(fmt.Sprintf("dist/sub/%02d", i)))
				}
				sub, err := a.walk("dist")
				a.do(err)
				a.do(a.fs.Rmdir(bg, sub, "sub"))
				a.do(a.fs.Rmdir(bg, fsys.Root, "dist"))
				a.waitFor("a held delete", func() bool { return len(a.fs.Status().Held) == 1 })
				if how == "mkdir" {
					build("dist", "new", 10)
				} else {
					build("dist.new", "new", 10)
					if how == "synced" {
						a.flush()
					}
					a.do(a.move("dist.new", "dist"))
				}
				a.flush()
				got := server(t, m)
				for i := range 20 {
					for _, p := range []string{fmt.Sprintf("dist/%02d", i), fmt.Sprintf("dist/sub/%02d", i)} {
						want := "old"
						if i < 10 {
							want = "new"
						}
						if got[p] != want {
							t.Fatalf("the server has %q in %s, want %q", got[p], p, want)
						}
					}
				}
				if len(a.tree()) != 22 {
					t.Fatalf("files whose delete waits are shown: %v", a.tree())
				}
				owner := m.Open(apitest.Grant{Actor: actor("owner")})
				holds, err := owner.Holds(bg)
				a.do(err)
				for _, h := range holds {
					if _, err := apitest.Settle(bg, owner, h.ID, approve); err != nil {
						t.Fatal(err)
					}
				}
				a.waitFor("the decision", func() bool { return len(a.fs.Status().Held) == 0 })
				a.flush()
				b.waitFor("agreement", func() bool { return fmt.Sprint(b.tree()) == fmt.Sprint(a.tree()) })
				equal(t, "server", server(t, m), a.tree())
			})
		}
	}
}

// A draft can be dropped while it is mounted, and come back.
func TestDriveClosedAndBack(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	a.do(a.save("f", "one"))
	a.flush()
	a.drive.gone.Store(true)
	a.do(a.save("f", "two"))
	a.waitFor("the state", func() bool { return a.fs.Status().State == Closed })
	if s := a.fs.Status(); s.Unsent != 1 || s.Error != "There is no such drive." {
		t.Errorf("status %+v", s)
	}
	before := a.drive.calls.Load()
	time.Sleep(2 * time.Second)
	if n := a.drive.calls.Load() - before; n > 5 {
		t.Errorf("asked %d times in 2 s", n)
	}
	if left := a.fs.Flush(bg); left != 1 {
		t.Errorf("%d changes left", left)
	}
	a.drive.gone.Store(false)
	a.waitFor("the edit", func() bool { return server(t, m)["f"] == "two" })
	if s := a.fs.Status(); s.State != Connected {
		t.Errorf("status %+v", s)
	}
}

func TestStatusNamesWhatStaysHere(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows shows no drive as a folder")
	}
	t.Parallel()
	a := newRig(t, apitest.NewMem("team"), "ada")
	a.do(a.mkdir("d"))
	a.do(a.save("d/f", "text"))
	a.do(a.save("d/.env", "secret"))
	a.do(a.save(".DS_Store", "x"))
	a.do(a.save("moved", "text"))
	a.flush()
	a.do(a.move("moved", ".env"))
	d, err := a.walk("d")
	a.do(err)
	if _, err := a.fs.Symlink(bg, d, "link", "f"); err != nil {
		t.Fatal(err)
	}
	if s := a.fs.Status(); s.Local != 3 || !slices.Equal(s.LocalPaths, []string{".env", "d/.env", "d/link"}) {
		t.Errorf("status %+v", s)
	}
}

func decide(t *testing.T, m *apitest.Mem, approve bool) {
	t.Helper()
	o := m.Open(apitest.Grant{Actor: actor("owner")})
	hs, err := o.Holds(bg)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hs {
		r, err := apitest.Settle(bg, o, h.ID, approve)
		t.Logf("settle %s approve=%v: %+v %v (files %d)", h.ID, approve, r, err, h.Files)
	}
}

// setupHeldFolder deletes a folder of files made just now, and has the delete held.
func setupHeldFolder(t *testing.T) (*apitest.Mem, *rig, *rig) {
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	a.do(a.mkdir("d"))
	for i := range 30 {
		a.do(a.save(fmt.Sprintf("d/%02d", i), fmt.Sprint("text", i)))
	}
	a.flush()
	aged(m)
	b.waitFor("files", func() bool { return len(b.tree()) == 31 })
	for i := range 30 {
		a.do(a.remove(fmt.Sprintf("d/%02d", i)))
	}
	a.do(a.fs.Rmdir(bg, 1, "d"))
	a.waitFor("held", func() bool { return len(a.fs.Status().Held) == 1 })
	return m, a, b
}

func TestHeldRefusedThenMovedOut(t *testing.T) {
	t.Parallel()
	m, a, b := setupHeldFolder(t)
	a.drive.partition(true)
	decide(t, m, false)
	b.do(b.move("d/07", "rescued"))
	b.flush()
	a.drive.partition(false)
	a.waitFor("decision", func() bool { return len(a.fs.Status().Held) == 0 })
	a.flush()
	time.Sleep(time.Second)
	a.flush()
	got := server(t, m)
	if got["rescued"] != "text7" {
		t.Fatalf("refused delete; bob moved d/07 to rescued; server now has %d entries, rescued=%q; holds=%d", len(got), got["rescued"], len(a.fs.Status().Held))
	}
}

func TestHeldRefusedThenOthersAdd(t *testing.T) {
	t.Parallel()
	for _, add := range []int{1, 100} {
		t.Run(fmt.Sprint(add), func(t *testing.T) {
			m, a, b := setupHeldFolder(t)
			a.drive.partition(true)
			decide(t, m, false)
			for i := range add {
				b.do(b.save(fmt.Sprintf("d/new%03d", i), "bob"))
			}
			b.flush()
			seq := b.seq(m)
			a.drive.partition(false)
			a.waitFor("decision and additions", func() bool {
				return a.fs.Seq() >= seq && len(a.fs.Status().Held) == 0
			})
			a.flush()
			got := server(t, m)
			h := a.fs.Status().Held
			if len(got) != 31+add || len(h) != 0 {
				t.Fatalf("refused delete of 30 files: server has %d entries (want %d), new holds %+v, ada sees %d", len(got), 31+add, h, len(a.tree()))
			}
		})
	}
}

func TestHeldApprovedAfterMkdirAgain(t *testing.T) {
	t.Parallel()
	for _, sub := range []bool{false, true} {
		t.Run(fmt.Sprint(sub), func(t *testing.T) {
			m, a, _ := setupHeldFolder(t)
			a.do(a.mkdir("d"))
			if sub {
				a.do(a.mkdir("d/empty"))
			}
			a.flush()
			t.Logf("before: ada %v", a.tree())
			decide(t, m, true)
			a.waitFor("decision", func() bool { return len(a.fs.Status().Held) == 0 })
			a.flush()
			time.Sleep(2 * time.Second)
			if _, err := a.walk("d"); err != nil {
				t.Fatalf("the folder made after the delete is gone: ada %v server %v", a.tree(), server(t, m))
			}
		})
	}
}

func TestHeldApprovedAfterSameContentAgain(t *testing.T) {
	t.Parallel()
	for _, folder := range []bool{false, true} {
		t.Run(fmt.Sprint(folder), func(t *testing.T) {
			var m *apitest.Mem
			var a *rig
			if folder {
				m, a, _ = setupHeldFolder(t)
				a.do(a.mkdir("d"))
			} else {
				m = apitest.NewMem("team")
				a = newRig(t, m, "ada")
				a.do(a.mkdir("d"))
				for i := range 30 {
					a.do(a.save(fmt.Sprintf("d/%02d", i), fmt.Sprint("text", i)))
				}
				a.flush()
				aged(m)
				for i := range 30 {
					a.do(a.remove(fmt.Sprintf("d/%02d", i)))
				}
				a.waitFor("held", func() bool { return len(a.fs.Status().Held) == 1 })
			}
			for i := range 30 { // rebuild: same output
				a.do(a.save(fmt.Sprintf("d/%02d", i), fmt.Sprint("text", i)))
			}
			a.flush()
			if n := len(a.tree()); n != 31 {
				t.Fatalf("setup %d", n)
			}
			decide(t, m, true)
			a.waitFor("decision", func() bool { return len(a.fs.Status().Held) == 0 })
			a.flush()
			time.Sleep(time.Second)
			if got := server(t, m); len(got) != 31 {
				t.Fatalf("30 files written again after the delete; after approval server has %d entries, ada %d", len(got), len(a.tree()))
			}
		})
	}
}

func TestHeldCrashBeforeOthersFilesReturn(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	for i := range 30 {
		b.do(b.save(fmt.Sprintf("%02d", i), "text"))
	}
	b.flush()
	a.waitFor("files", func() bool { return len(a.tree()) == 30 })
	for i := range 30 {
		a.do(a.remove(fmt.Sprintf("%02d", i)))
	}
	a.waitFor("held", func() bool { return len(a.fs.Status().Held) == 1 })
	a.crash()
	a.open()
	time.Sleep(5 * time.Second)
	if n := len(a.tree()); n != 30 {
		t.Fatalf("5 s after a crash, others' files of a held delete are still hidden: %d of 30 shown", n)
	}
}

func TestHeldRefusedDeleteCarriedOut(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	a.do(a.mkdir("d"))
	for i := range 10 {
		a.do(a.save(fmt.Sprintf("d/%02d", i), "text"))
	}
	a.flush()
	aged(m)
	b.waitFor("files", func() bool { return len(b.tree()) == 11 })
	for i := range 10 {
		a.do(a.remove(fmt.Sprintf("d/%02d", i)))
	}
	a.do(a.fs.Rmdir(bg, 1, "d"))
	a.waitFor("held", func() bool { return len(a.fs.Status().Held) == 1 })
	a.drive.partition(true)
	decide(t, m, false)
	for i := range 40 {
		b.do(b.save(fmt.Sprintf("d/new%03d", i), "bob"))
	}
	b.flush()
	a.drive.partition(false)
	time.Sleep(4 * time.Second)
	a.flush()
	got := server(t, m)
	if len(got) != 51 {
		t.Fatalf("the person refused the delete of 10 files; server has %d entries, want 51; d/00=%q holds=%d", len(got), got["d/00"], len(a.fs.Status().Held))
	}
}

func TestHeldApprovedAfterMovedOut(t *testing.T) {
	t.Parallel()
	m, a, b := setupHeldFolder(t)
	b.do(b.move("d/07", "rescued"))
	b.flush()
	time.Sleep(2 * time.Second)
	decide(t, m, true)
	a.waitFor("decision", func() bool { return len(a.fs.Status().Held) == 0 })
	a.flush()
	time.Sleep(time.Second)
	if got := server(t, m); got["rescued"] != "text7" {
		t.Fatalf("bob moved d/07 out before the approval; server %v", got)
	}
}

// A new folder turns out to be one that it was moved into meanwhile.
func TestNewFolderMovedIntoItself(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	b.do(b.mkdir("d2"))
	b.do(b.save("d2/f", "f"))
	b.flush()
	a.waitRead("d2/f", "f")
	hold := make(chan struct{})
	a.drive.mu.Lock()
	a.drive.hold = hold
	a.drive.mu.Unlock()
	a.do(a.mkdir("d0"))
	a.waitFor("a commit", func() bool { return a.drive.held.Load() > 0 })
	a.do(a.mkdir("d2/d0"))
	a.do(a.move("d0", "d2/d0/d3"))
	a.do(a.save("d2/d0/d3/g", "g"))
	b.do(b.move("d2", "d0"))
	b.flush()
	a.drive.mu.Lock()
	a.drive.hold = nil
	a.drive.mu.Unlock()
	close(hold)
	a.flush()
	a.waitFor("the same", func() bool { return a.fs.Seq() >= a.seq(m) })
	got := a.tree()
	equal(t, "ada", got, server(t, m))
	if got["d0/d0/d3/g"] != "g" || got["d0/f"] != "f" {
		t.Errorf("ada has %v", got)
	}
}

// A program saves what it made from an older version, and the file is deleted
// before that is sent. Nobody here ever saw the newer version.
func TestDeleteAfterSaveOverUnseen(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	a.do(a.save("f", "one\n"))
	a.flush()
	b.waitRead("f", "one\n")
	b.do(b.save("f", "one\nbob\n"))
	b.flush()
	a.waitFor("news", func() bool {
		ino, err := a.walk("f")
		a.do(err)
		at, _ := a.fs.Getattr(bg, ino)
		return at.Size == 8
	})
	a.drive.partition(true)
	a.do(a.save("f", "one\nada\n"))
	a.do(a.remove("f"))
	a.drive.partition(false)
	a.flush()
	if got := server(t, m)["f"]; got != "one\nbob\n" {
		t.Errorf("the server has %q", got)
	}
}

// macOS keeps attributes in a file of their own, and does not move or delete it.
func TestSidecarsGoAlong(t *testing.T) {
	defer func(was bool) { sidecars = was }(sidecars)
	sidecars = true
	a := newRig(t, apitest.NewMem("team"), "ada")
	a.do(a.mkdir("in"))
	a.do(a.mkdir("out"))
	a.do(a.save("in/doc", "text"))
	a.do(a.save("in/._doc", "attributes"))
	a.do(a.move("in/doc", "out/paper"))
	if got, err := a.read("out/._paper"); got != "attributes" {
		t.Errorf("attributes: %q %v", got, err)
	}
	a.do(a.remove("out/paper"))
	if _, err := a.walk("out/._paper"); err == nil {
		t.Error("the attributes of a deleted file are still there")
	}
}

// Someone deletes a file that a program here has open, and it writes on.
func TestWriteAfterDeleteElsewhere(t *testing.T) {
	t.Parallel()
	for _, taken := range []bool{false, true} {
		m := apitest.NewMem("team")
		a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
		a.do(a.mkdir("d"))
		a.do(a.save("d/log.md", "one\n"))
		b.waitRead("d/log.md", "one\n")
		ino, err := b.walk("d/log.md")
		b.do(err)
		b.do(b.fs.Open(bg, ino, true))
		a.do(a.remove("d/log.md"))
		a.flush()
		if taken {
			a.do(a.save("d/log.md", "other\n"))
			a.flush()
		}
		b.waitFor("the delete", func() bool { return b.fs.Seq() >= b.seq(m) })
		b.do(b.fs.Write(bg, ino, []byte("two\n"), 4))
		b.do(b.fs.Sync(bg, ino))
		b.fs.Release(bg, ino, true)
		b.flush()
		kept := false
		for _, text := range server(t, m) {
			kept = kept || text == "one\ntwo\n" || strings.Contains(text, "two\n") && strings.Contains(text, "other\n")
		}
		if !kept {
			t.Errorf("taken %v: the server has %q", taken, server(t, m))
		}
		equal(t, "bob", b.tree(), server(t, m))
	}
}

// A program looks for a file, finds none, and makes it. Someone else just did.
func TestNewFileOverOneJustMade(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"in place", "rename", "during open", "listed", "moved", "moved, rename"} {
		m := apitest.NewMem("team")
		a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
		if strings.HasSuffix(how, "rename") {
			a.do(a.save("plan.tmp", "from ada\n"))
			a.flush()
		}
		switch how {
		case "listed":
			a.fs.order.Lock()
			b.do(b.save("plan.md", "from bob\n"))
			b.flush()
			info, err := b.drive.Info(bg)
			b.do(err)
			a.do(a.fs.listAll(bg, info))
			a.fs.order.Unlock()
		case "moved", "moved, rename":
			b.do(b.save("draft.md", "from bob\n"))
			b.flush()
			a.waitRead("draft.md", "from bob\n")
			b.do(b.move("draft.md", "plan.md"))
		default:
			b.do(b.save("plan.md", "from bob\n"))
		}
		a.waitFor("news", func() bool { _, err := a.walk("plan.md"); return err == nil })
		switch how {
		case "rename", "moved, rename":
			a.do(a.move("plan.tmp", "plan.md"))
		case "during open":
			file, err := a.fs.Create(bg, fsys.Root, "plan.md", 0o644, false)
			a.do(err)
			a.do(a.fs.Write(bg, file.Ino, []byte("ada\n"), 5))
			a.do(a.fs.Write(bg, file.Ino, []byte("from "), 0))
			a.do(a.fs.Sync(bg, file.Ino))
		default:
			a.do(a.save("plan.md", "from ada\n"))
		}
		a.flush()
		got := server(t, m)
		if all := fmt.Sprintf("%q", got); got["plan.md"] != "from bob\n" || len(got) != 2 || !strings.Contains(all, `"from ada\n"`) {
			t.Errorf("%s: the server has %s", how, all)
		}
		equal(t, how, a.tree(), got)
	}
}

// Someone else gives the name of a file that a program has read to another one,
// which has a new save from here. The program then replaces it all the same.
func TestReplaceAFileMovedDuringItsSave(t *testing.T) {
	t.Parallel()
	for i := range 6 {
		sent, tmp := i%2 == 0, []string{"log.tmp", ".log.tmp", ""}[i/2]
		m := apitest.NewMem("team")
		a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
		a.do(a.save("log.txt", "old log\n"))
		a.do(a.save("deep.md", "deep\n"))
		a.flush()
		b.waitRead("log.txt", "old log\n")
		b.waitRead("deep.md", "deep\n")
		if tmp != "" {
			b.do(b.save(tmp, "old log\nbob's log\n"))
			b.flush()
		}
		ino, err := b.walk("deep.md")
		b.do(err)
		b.do(b.fs.Write(bg, ino, []byte("bob's line\n"), 5)) // not sent until it is synced

		a.do(a.remove("log.txt"))
		a.flush()
		a.do(a.move("deep.md", "log.txt"))
		a.flush()
		b.waitFor("the move", func() bool { now, err := b.walk("log.txt"); return err == nil && now == ino })
		if sent {
			b.do(b.fs.Sync(bg, ino))
			b.flush()
		}
		if tmp == "" {
			b.drive.partition(true)
			b.do(b.save("log.txt", "old log\nbob's log\n"))
			b.crash()
			b.open()
			b.drive.partition(false)
		} else {
			b.do(b.move(tmp, "log.txt"))
		}
		b.flush()
		got := server(t, m)
		if all := fmt.Sprintf("%q", got); got["log.txt"] != "deep\nbob's line\n" || len(got) != 2 || !strings.Contains(all, `"old log\nbob's log\n"`) {
			t.Errorf("%q, sent %v: the server has %s", tmp, sent, all)
		}
		equal(t, fmt.Sprint("sent ", sent), b.tree(), got)
	}
}
