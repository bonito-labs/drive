package vfs

import (
	"strconv"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/fsys"
)

func TestMountedAppendLog(t *testing.T) {
	const name = "events.jsonl"
	const seed = "{\"writer\":\"seed\"}\n"
	const remote = "{\"writer\":\"ada\"}\n"
	const local = "{\"writer\":\"bob\"}\n"
	for _, method := range []string{"offset", "truncate", "rename"} {
		t.Run(method, func(t *testing.T) {
			m := apitest.NewMem("team")
			a := newRig(t, m, "ada")
			a.do(a.save(name, seed))
			a.flush()
			b := newRig(t, m, "bob")
			b.fs.opt.AppendLogs = []string{name}
			b.waitRead(name, seed)
			b.drive.partition(true)
			switch method {
			case "offset":
				ino, err := b.walk(name)
				b.do(err)
				b.do(b.fs.Write(bg, ino, []byte(local), int64(len(seed))))
				b.do(b.fs.Sync(bg, ino))
			case "truncate":
				b.do(b.save(name, seed+local))
			case "rename":
				b.do(b.save(".events.tmp", seed+local))
				b.do(b.move(".events.tmp", name))
			}
			a.do(a.save(name, seed+remote))
			a.flush()
			b.drive.partition(false)
			b.flush()
			equal(t, "server", server(t, m), map[string]string{name: seed + remote + local})
		})
	}
}

func TestAppendLogBoundaries(t *testing.T) {
	for _, pair := range []struct{ base, now, own, want string }{
		{"", "a\n", "b\n", "a\nb\n"},
		{"s\n", "s\na\nb\nc\n", "s\nb\nd\n", "s\na\nb\nc\nd\n"},
		{"s\n", "s\na\nb\nc\n", "s\nb\n", "s\na\nb\nc\n"},
		{"s\n", "s\na\nb\n", "s\nb\na\n", ""},
		{"s\n", "s\na\n", "s\nb\na\n", ""},
		{"s\n", "s\na\n", "s\nb\nb\n", ""},
		{"s\n", "s\na\na\n", "s\nb\n", ""},
		{"s\n", "s\na\n", "z\nb\n", ""},
		{"s\n", "z\na\n", "s\nb\n", ""},
		{"s", "sa\n", "sb\n", ""},
		{"s\n", "s\na", "s\nb\n", ""},
		{"s\n", "s\na\n", "s\nb", ""},
		{"s\n", "s\na\n", "s\n\xff\n", ""},
		{"s\n", "s\na\n", "s\nb\x00\n", ""},
	} {
		got, ok := joinLog([]byte(pair.base), []byte(pair.now), []byte(pair.own))
		if ok != (pair.want != "") || string(got) != pair.want {
			t.Errorf("%q: got %q, %t", pair, got, ok)
		}
	}
}

func TestAppendLogSize(t *testing.T) {
	for _, size := range []int{0, api.MaxInline - 3, api.MaxInline + 1, api.BlockSize, api.BlockSize + 3} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			const name = "events.txt"
			seed := ""
			if size != 0 {
				seed = strings.Repeat("x", size-1) + "\n"
			}
			m := apitest.NewMem("team")
			a := newRig(t, m, "ada")
			a.do(a.save(name, seed))
			a.flush()
			b := newRig(t, m, "bob")
			b.fs.opt.AppendLogs = []string{name}
			b.waitRead(name, seed)
			b.drive.partition(true)
			b.do(b.save(name, seed+"B\n"))
			a.do(a.save(name, seed+"A\n"))
			a.flush()
			b.drive.partition(false)
			b.flush()
			if got := server(t, m); len(got) != 1 || got[name] != seed+"A\nB\n" {
				t.Fatalf("wanted both appends, got %d files, %d bytes in main", len(got), len(got[name]))
			}
		})
	}
}

// Both writers started with no file. Let the remote save land while the
// first commit from this mount is already on the wire.
func TestAppendLogCreation(t *testing.T) {
	const name = "work.records"
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	b.fs.opt.AppendLogs = []string{name}
	gate := make(chan struct{})
	b.drive.mu.Lock()
	b.drive.hold = gate
	b.drive.mu.Unlock()
	// Keep writing while the first combined save is still on the wire.
	joining, advance := make(chan struct{}), make(chan struct{})
	wrote := false
	b.drive.ops = func(req api.CommitRequest) {
		if !wrote && req.Ops[0].Base != 0 {
			wrote = true
			close(joining)
			<-advance
		}
	}
	b.do(b.save(name, "bob-1\n"))
	b.waitFor("commit on its way", func() bool { return b.drive.held.Load() > 0 })
	a.do(a.save(name, "ada-1\n"))
	a.flush()
	close(gate)
	func() {
		defer close(advance)
		b.waitFor("combined creation", func() bool {
			select {
			case <-joining:
				return true
			default:
				return false
			}
		})
		ino, err := b.walk(name)
		b.do(err)
		b.do(b.fs.Write(bg, ino, []byte("bob-2\n"), int64(len("bob-1\n"))))
		b.do(b.fs.Sync(bg, ino))
	}()
	b.flush()
	want := map[string]string{name: "ada-1\nbob-1\nbob-2\n"}
	equal(t, "server", server(t, m), want)
	equal(t, "mount", b.tree(), want)
}

func TestAppendLogRecovery(t *testing.T) {
	const name = "work.log"
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	a.do(a.save(name, "seed\n"))
	a.flush()
	b := newRig(t, m, "bob")
	b.fs.opt.AppendLogs = []string{name}
	b.waitRead(name, "seed\n")
	b.drive.partition(true)
	b.do(b.save(name, "seed\nB1\n"))
	a.do(a.save(name, "seed\nA1\n"))
	a.flush()
	b.drive.partition(false)
	b.flush()
	equal(t, "merged", server(t, m), map[string]string{name: "seed\nA1\nB1\n"})
	b.drive.partition(true)
	b.do(b.save(name, "seed\nB1\nB2\n"))
	b.do(b.fs.journal.flush(false))
	b.crash()
	a.waitRead(name, "seed\nA1\nB1\n")
	a.do(a.save(name, "seed\nA1\nB1\nA2\n"))
	a.flush()
	var err error
	b.fs, err = Open(bg, Options{Drive: b.drive, Dir: b.dir, AppendLogs: []string{name}})
	b.do(err)
	b.drive.partition(false)
	b.flush()
	equal(t, "recovered", server(t, m), map[string]string{name: "seed\nA1\nB1\nA2\nB2\n"})
}

func TestAppendLogOtherEdits(t *testing.T) {
	for _, tc := range []struct{ label, path, mine string }{
		{"ordinary", "another.log", "seed\nbob\n"},
		{"different folder", "folder/work.log", "seed\nbob\n"},
		{"partial", "work.log", "seed\nbob"},
		{"rewrite", "work.log", "edited\nbob\n"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			m := apitest.NewMem("team")
			a := newRig(t, m, "ada")
			a.do(a.save("work.log", "seed\n"))
			a.flush()
			b := newRig(t, m, "bob")
			b.fs.opt.AppendLogs = []string{tc.path}
			b.waitRead("work.log", "seed\n")
			b.drive.partition(true)
			b.do(b.save("work.log", tc.mine))
			a.do(a.save("work.log", "seed\nada\n"))
			a.flush()
			b.drive.partition(false)
			b.flush()
			got := server(t, m)
			if len(got) != 2 || got["work.log"] != "seed\nada\n" {
				t.Fatalf("expected a conflict copy: %q", got)
			}
			delete(got, "work.log")
			for _, copy := range got {
				if copy != tc.mine {
					t.Fatalf("copy: %q", copy)
				}
			}
		})
	}
}

// An editor truncates the log between plan and fill. Its next write must
// get the usual quiet period before the mount tries to send anything.
func TestAppendLogTruncateDuringPlan(t *testing.T) {
	const name = "events.jsonl"
	m := apitest.NewMem("team")
	b := newRig(t, m, "bob")
	b.do(b.save(name, "seed\n"))
	b.flush()
	f := b.fs
	f.order.Lock()
	defer f.order.Unlock()
	f.opt.AppendLogs = []string{name}
	b.do(b.save(name, "seed\nB1\n"))
	ino, err := b.walk(name)
	b.do(err)
	f.mu.Lock()
	items := f.plan([]*node{f.nodes[ino]})
	f.mu.Unlock()
	if len(items) != 1 {
		t.Fatal("expected a planned save")
	}
	zero := int64(0)
	_, err = f.Setattr(bg, ino, fsys.SetAttr{Size: &zero})
	b.do(err)
	got, err := f.fill(bg, items)
	b.do(err)
	if len(got) != 0 {
		t.Fatal("planned the intermediate empty snapshot")
	}
	// plan may also have run while cut already had the new generation
	// under its I/O lock, before edited recorded the time of the change.
	f.mu.Lock()
	items = f.plan([]*node{f.nodes[ino]})
	f.mu.Unlock()
	got, err = f.fill(bg, items)
	b.do(err)
	if len(got) != 0 {
		t.Fatal("sent the empty snapshot before the writer was done")
	}
}
