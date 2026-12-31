package store

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/remote"
	"github.com/bonito-labs/drive/internal/sharedlog"
)

// openReal opens a computer on the real log.
func openReal(t testing.TB, dir string, objects remote.Objects) *Store {
	t.Helper()
	log, err := sharedlog.Open(bg, objects, sharedlog.Options{})
	check(t, err)
	s, err := Open(dir, Options{Shared: log, Log: quiet()})
	check(t, err)
	t.Cleanup(func() { s.Close() })
	return s
}

// realTeam is Ada's drive on two computers.
func realTeam(t testing.TB, objects remote.Objects) (stores [2]*Store, drives [2]api.Drive, way *cable) {
	t.Helper()
	stores[0] = openReal(t, t.TempDir(), objects)
	made, err := stores[0].Setup(bg, "Ada", "laptop")
	check(t, err)
	a, err := stores[0].Account(made.Secret, "")
	check(t, err)
	info, err := a.CreateDrive(bg, "Work")
	check(t, err)
	way = &cable{Objects: objects}
	stores[1] = openReal(t, t.TempDir(), way)
	for i, s := range stores {
		a, err := s.Account(made.Secret, "")
		check(t, err)
		drives[i], err = a.Open(bg, info.ID)
		check(t, err)
	}
	return stores, drives, way
}

func newestRound(t testing.TB, objects remote.Objects) (name string) {
	t.Helper()
	check(t, objects.List(bg, "log/", "", func(o remote.Object) error { name = o.Name; return nil }))
	return name
}

// cable is the way of one computer to the storage.
type cable struct {
	remote.Objects
	cut atomic.Bool
}

func (c *cable) Get(ctx context.Context, name string, offset, length int64) (io.ReadCloser, error) {
	if c.cut.Load() {
		return nil, remote.ErrUnavailable
	}
	return c.Objects.Get(ctx, name, offset, length)
}

func (c *cable) Create(ctx context.Context, name string, data []byte) error {
	if c.cut.Load() {
		return remote.ErrUnavailable
	}
	return c.Objects.Create(ctx, name, data)
}

// The newest round is damaged after one computer took it. The other goes on
// when the first has put a copy of everything into the storage.
func TestSharedDamagedRound(t *testing.T) {
	t.Parallel()
	for _, waits := range []bool{false, true} { // whether a write waits to learn if it was saved
		t.Run(fmt.Sprint("waits=", waits), func(t *testing.T) {
			objects := remote.NewMemory()
			stores, drives, way := realTeam(t, objects)
			s, d := stores[1], drives[1]
			check(t, s.Refresh(bg))
			req := api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{put("mine.txt", send(t, d, []byte("mine")))}}
			check(t, stores[0].Refresh(bg))
			way.cut.Store(true)
			if waits {
				if _, err := d.Commit(bg, req); api.CodeOf(err) != api.CodeUnavailable || !s.Shared().Unknown {
					t.Fatal(err)
				}
			}
			save(t, drives[0], "a.txt", 0, send(t, drives[0], []byte("hello")))
			check(t, objects.Put(bg, newestRound(t, objects), []byte("rubbish")))
			way.cut.Store(false)
			start := time.Now()
			_, err := d.Commit(bg, req)
			if api.CodeOf(err) != api.CodeUnavailable || !strings.Contains(err.Error(), "damaged") || !strings.Contains(err.Error(), "bonito cloud disconnect") {
				t.Fatal("the person does not learn what to do:", err)
			}
			t.Log(time.Since(start))
			if _, err := d.Info(bg); err != nil {
				t.Fatal("reading stopped too:", err)
			}
			// It also opens like that, as leaving the storage needs it.
			if !waits {
				check(t, s.Close())
				s = openReal(t, s.dir, way)
				d, err = (&Account{s: s, token: d.(*Drive).by.token}).Open(bg, d.(*Drive).id)
				check(t, err)
			}
			// The first computer learns that its copy is wanted.
			check(t, stores[0].snapshotIfDue(bg, true))
			first, err := d.Commit(bg, req)
			check(t, err)
			if again, err := d.Commit(bg, req); err != nil || again.Seq != first.Seq {
				t.Fatal(again, err)
			}
			if got := textOf(t, d, "a.txt"); got != "hello" {
				t.Fatal(got)
			}
			equalAll(t, stores[0], s)
		})
	}
}

// All snapshots are damaged. A computer that has everything makes a new one.
func TestSharedReplacesDamagedSnapshots(t *testing.T) {
	t.Parallel()
	log := &noSnapshot{line: newBucket().line()}
	s, err := Open(t.TempDir(), Options{Shared: log, Log: quiet()})
	check(t, err)
	defer s.Close()
	_, err = s.Setup(bg, "Ada", "x")
	check(t, err)
	log.damaged.Store(true)
	check(t, s.snapshotIfDue(bg, true))
	if !log.saved.Load() {
		t.Fatal("no new computer can ever join")
	}
}

type noSnapshot struct {
	*line
	damaged, saved atomic.Bool
}

func (n *noSnapshot) Latest(ctx context.Context) (sharedlog.Snapshot, error) {
	if n.damaged.Load() {
		return sharedlog.Snapshot{}, fmt.Errorf("%w: no snapshot can be used", sharedlog.ErrDamaged)
	}
	return n.line.Latest(ctx)
}

func (n *noSnapshot) Save(ctx context.Context, s sharedlog.Snapshot, file string) error {
	if n.damaged.Load() {
		n.saved.Store(true)
	}
	return n.line.Save(ctx, s, file)
}

// What is damaged on the disk of one computer does not become what new ones begin with.
func TestSharedDamagedDatabaseIsNoSnapshot(t *testing.T) {
	t.Parallel()
	g := newTeam(t, 1)
	s := g.stores[0]
	for i := range 50 {
		save(t, g.drives[0], fmt.Sprintf("%d.txt", i), 0, send(t, g.drives[0], noise(2000)))
	}
	check(t, s.Close())
	name := filepath.Join(s.dir, databaseFile)
	data, err := os.ReadFile(name)
	check(t, err)
	var root int
	check(t, onDatabase(bg, databaseURL(name), func(q *conn) error {
		_, err := q.get(`SELECT rootpage FROM sqlite_schema WHERE name = 'changes'`, nil, &root)
		return err
	}))
	copy(data[(root-1)*4096:], make([]byte, 200))
	check(t, os.WriteFile(name, data, 0o600))
	s, err = openEnd(s.dir, g.b.line(), nil)
	check(t, err)
	defer s.Close()
	saves := func() int {
		g.b.mu.Lock()
		defer g.b.mu.Unlock()
		return g.b.saves
	}
	before := saves()
	s.sh.saving.Lock()
	err = s.snapshot(bg)
	s.sh.saving.Unlock()
	if err == nil || saves() != before {
		t.Fatal("a damaged copy went into the storage")
	}
}

// A write finds that the rounds it lacks are gone. Whoever watches learns what
// the snapshot brought.
func TestSharedJumpWakesWatchers(t *testing.T) {
	t.Parallel()
	for _, unknown := range []bool{false, true} {
		t.Run(fmt.Sprint("unknown=", unknown), func(t *testing.T) {
			g := newTeam(t, 2)
			e, s, d := g.ends[1], g.stores[1], g.drives[1].(*Drive)
			check(t, s.Refresh(bg))
			var held atomic.Bool
			held.Store(true)
			// Nothing but the write itself asks the log.
			var once sync.Once
			e.hook(func(call string, _ int64) error {
				if call == "read" && held.Load() {
					return fs.ErrNotExist
				}
				if call != "append" {
					return nil
				}
				once.Do(func() {
					for i := range 3 {
						save(t, g.drives[0], fmt.Sprint(i), 0, send(t, g.drives[0], []byte("x")))
					}
					g.stores[0].sh.saving.Lock()
					check(t, g.stores[0].snapshot(bg))
					g.stores[0].sh.saving.Unlock()
					g.b.forget()
					held.Store(false)
				})
				if unknown {
					return sharedlog.ErrUnknown
				}
				return sharedlog.ErrCompacted
			}, nil)
			_, changed, _ := s.hub.follow(d.n)
			go s.write(bg, func(x *txn) error { // tells nobody by itself
				return x.exec(`INSERT INTO meta (key, value) VALUES ('mine', 1) ON CONFLICT DO NOTHING`)
			})
			select {
			case <-changed:
			case <-time.After(20 * time.Second):
				t.Fatal("nobody was told of the changes in the snapshot")
			}
			e.hook(nil, nil)
		})
	}
}

// An idle computer asks seldom, also while a drive is mounted, whose program
// looks every few seconds whether something waits. Anything that happens makes
// it ask often again.
func TestSharedAsksSeldomWhenIdle(t *testing.T) {
	oldFor, oldIdle := activeFor, pollIdle
	defer func() { activeFor, pollIdle = oldFor, oldIdle }()
	activeFor, pollIdle = 300*time.Millisecond, 3*time.Second
	g := newTeam(t, 2)
	d := g.drives[1].(*Drive)
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	seqs, err := d.Watch(ctx, 0)
	check(t, err)
	go func() {
		for range seqs {
		}
	}()
	var reads atomic.Int64
	g.ends[1].hook(func(call string, _ int64) error {
		if call == "read" {
			reads.Add(1)
		}
		return nil
	}, nil)
	mounted := func(d time.Duration) int64 {
		from := reads.Load()
		for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			a, err := g.stores[1].Account(g.tokens[1], "")
			check(t, err)
			on, err := a.Open(bg, g.drive)
			check(t, err)
			_, err = on.Holds(bg)
			check(t, err)
			_, err = on.Changes(bg, 0, 0)
			check(t, err)
		}
		return reads.Load() - from
	}
	mounted(time.Second)
	if n := mounted(2 * time.Second); n > 5 {
		t.Fatal("an idle computer asked", n, "times")
	}
	// Somebody looks into a folder, while the pause is long.
	from := time.Now()
	n := reads.Load()
	_, err = d.List(bg, api.ListOptions{})
	check(t, err)
	for reads.Load() < n+5 {
		if time.Since(from) > 2*time.Second {
			t.Fatal("it did not begin to ask often")
		}
		time.Sleep(5 * time.Millisecond)
	}
	mounted(time.Second)
	n = reads.Load()
	from = time.Now()
	check(t, g.stores[1].write(bg, func(x *txn) error {
		return x.exec(`INSERT INTO meta (key, value) VALUES ('mine', 1)`)
	}))
	for reads.Load() < n+5 {
		if time.Since(from) > 2*time.Second {
			t.Fatal("it did not begin to ask often after a change")
		}
		time.Sleep(5 * time.Millisecond)
	}
	for _, s := range g.stores {
		check(t, s.Close())
	}
}

// A folder that was copied to another computer has the same name in the log.
// The two notice, since each needs to know what comes from others.
func TestSharedCopiedFolder(t *testing.T) {
	t.Parallel()
	g := newTeam(t, 1)
	s := g.stores[0]
	check(t, s.Refresh(bg))
	twin, err := openEnd(copyOf(t, s), g.b.line(), nil)
	check(t, err)
	defer twin.Close()
	d := g.on(t, twin, 0)
	for i := range 3 {
		save(t, g.drives[0], fmt.Sprint("a", i), 0, send(t, g.drives[0], []byte("a")))
		save(t, d, fmt.Sprint("b", i), 0, send(t, d, []byte("b")))
	}
	equalAll(t, s, twin)
	one, err := s.readLocal()
	check(t, err)
	two, err := twin.readLocal()
	check(t, err)
	if one[computerKey] == two[computerKey] {
		t.Fatal("both computers go by one name")
	}
	if one[othersKey] == "" || two[othersKey] == "" {
		t.Fatal("they do not know the time of each other")
	}
}

// A write that failed must not keep the storage from being cleaned up.
func TestSharedCompactsAlsoAfterTrouble(t *testing.T) {
	old := compactEvery
	defer func() { compactEvery = old }()
	compactEvery = 100 * time.Millisecond
	b := newBucket()
	var called atomic.Int64
	log := &compacts{line: b.line(), called: &called}
	log.hook(func(call string, _ int64) error {
		if called.Load() < 0 {
			return remote.ErrFull
		}
		return nil
	}, nil)
	s, err := Open(t.TempDir(), Options{Shared: log, Log: quiet()})
	check(t, err)
	called.Store(-1 << 40)
	if _, err := s.Setup(bg, "Ada", "x"); err == nil {
		t.Fatal("saved in full storage")
	}
	for end := time.Now().Add(10 * time.Second); called.Load() < -1<<40+3; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("full storage is never cleaned up")
		}
	}
	check(t, s.Close())
}

type compacts struct {
	*line
	called *atomic.Int64
}

func (c *compacts) Compact(context.Context) error { c.called.Add(1); return nil }

// The snapshot that would help is of a newer version.
func TestSharedJumpToNewerSnapshot(t *testing.T) {
	t.Parallel()
	g := newTeam(t, 2)
	check(t, g.stores[1].Refresh(bg))
	g.ends[1].hook(func(string, int64) error { return remote.ErrUnavailable }, nil)
	save(t, g.drives[0], "a.txt", 0, send(t, g.drives[0], []byte("hello")))
	g.stores[0].sh.saving.Lock()
	err := g.stores[0].snapshot(bg)
	g.stores[0].sh.saving.Unlock()
	check(t, err)
	g.b.forget()
	g.b.mu.Lock()
	g.b.snap.Schema = len(migrations) + 1
	g.b.mu.Unlock()
	g.ends[1].hook(nil, nil)
	if err := g.stores[1].Refresh(bg); err == nil || !strings.Contains(err.Error(), "Update Bonito") {
		t.Fatal(err)
	}
	if !g.stores[1].Shared().Newer {
		t.Fatal("it does not say so")
	}
}

// Somebody sets the clock back. That must not make old news count as fresh.
func TestSharedClockSetBack(t *testing.T) {
	t.Parallel()
	sh := &shared{heard: wall().Add(time.Hour)}
	if sh.silence() < trustFor {
		t.Fatal("it trusts what it heard in the future")
	}
}

// A power cut takes the end of the log of the database, which is not synced at
// each write. What was acknowledged comes back from the storage.
func TestSharedPowerCut(t *testing.T) {
	t.Parallel()
	g := newTeam(t, 1)
	first := g.stores[0]
	check(t, first.call(bg, func() error { return first.checkpoint(first.sh.look, "TRUNCATE") }))
	var left []string
	// A checkpoint syncs the log first, so nothing of it could get lost after one.
	// This reader keeps others from making one.
	check(t, first.apart(func(q *conn) error {
		_, err := q.place()
		check(t, err)
		for i := range 20 {
			save(t, g.drives[0], fmt.Sprintf("%d.txt", i), 0, send(t, g.drives[0], noise(3000)))
		}
		for _, part := range []int64{0, 1, 3, 7, 10} {
			dir := copyOf(t, first)
			wal := filepath.Join(dir, databaseFile+"-wal")
			info, err := os.Stat(wal)
			check(t, err)
			check(t, os.Truncate(wal, info.Size()*part/10+part))
			left = append(left, dir)
		}
		return nil
	}))
	for i, dir := range left {
		s, err := openEnd(dir, g.b.line(), nil)
		check(t, err)
		equalAll(t, first, s)
		save(t, g.on(t, s, 0), fmt.Sprintf("after %d.txt", i), 0, send(t, g.on(t, s, 0), noise(3000)))
		equalAll(t, first, s)
		check(t, s.Close())
	}
}

// The disk fills up between the storage and the database here.
func TestSharedDiskFullAfterAppend(t *testing.T) {
	t.Parallel()
	g := newTeam(t, 2)
	s, d := g.stores[0], g.drives[0]
	most := func(pages int) {
		t.Helper()
		check(t, s.call(bg, func() error {
			var now int
			_, err := s.sh.main.get(fmt.Sprintf(`PRAGMA max_page_count = %d`, pages), nil, &now)
			return err
		}))
	}
	req := api.CommitRequest{Key: api.NewKey()}
	for i := range 30 {
		req.Ops = append(req.Ops, put(fmt.Sprintf("%d.bin", i), send(t, d, noise(10000))))
	}
	info, err := d.Info(bg)
	check(t, err)
	_, changed, _ := s.hub.follow(d.(*Drive).n)
	most(pragma(t, s, "page_count"))
	_, err = d.Commit(bg, req)
	if api.CodeOf(err) != api.CodeUnavailable {
		t.Fatal(err)
	}
	if now, err := d.Info(bg); err != nil || now.Seq != info.Seq {
		t.Fatal("half of it can be seen:", now, err)
	}
	most(1 << 30)
	first, err := d.Commit(bg, req)
	check(t, err)
	if first.Seq != info.Seq+1 {
		t.Fatal("it was done twice:", first.Seq)
	}
	select {
	case <-changed:
	case <-time.After(10 * time.Second):
		t.Fatal("nobody was told")
	}
	equalAll(t, g.stores...)
}
