package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/history"
	"github.com/bonito-labs/drive/internal/remote"
	"github.com/bonito-labs/drive/internal/sharedlog"
)

func init() {
	pollEvery, pollIdle, settleFor = 20*time.Millisecond, 200*time.Millisecond, time.Second
	lastWait, settleLate, lockWait = 200*time.Millisecond, 500*time.Millisecond, time.Second
}

// bucket is what several computers share in a test.
type bucket struct {
	mu      sync.Mutex
	id      string
	rounds  map[int64]sharedlog.Round
	gone    int64 // rounds up to this one were removed
	snap    sharedlog.Snapshot
	data    []byte
	saves   int
	objects *remote.Memory
}

func newBucket() *bucket {
	return &bucket{id: newID("shr"), rounds: map[int64]sharedlog.Round{}, objects: remote.NewMemory()}
}

func (b *bucket) len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.rounds) + int(b.gone)
}

// line is the way of one computer to the bucket.
type line struct {
	*bucket
	mu     sync.Mutex
	before func(call string, seq int64) error // the call has no effect when it fails
	after  func(call string, seq int64) error // only the answer is lost
	dead   atomic.Bool
}

func (b *bucket) line() *line { return &line{bucket: b} }

func (e *line) hook(before, after func(call string, seq int64) error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.before, e.after = before, after
}

var errCable = errors.New("no connection")

func (e *line) do(ctx context.Context, call string, seq int64, fn func() error) error {
	e.mu.Lock()
	before, after := e.before, e.after
	e.mu.Unlock()
	if e.dead.Load() {
		return errCable
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if before != nil {
		if err := before(call, seq); err != nil {
			return err
		}
	}
	e.bucket.mu.Lock()
	err := fn()
	e.bucket.mu.Unlock()
	if err == nil && after != nil {
		err = after(call, seq)
	}
	return err
}

func (e *line) ID() string { return e.id }

func (e *line) Append(ctx context.Context, r sharedlog.Round) error {
	return e.do(ctx, "append", r.Seq, func() error {
		if _, ok := e.rounds[r.Seq]; ok || r.Seq <= e.gone {
			return sharedlog.ErrTaken
		}
		if r.Seq != int64(len(e.rounds))+e.gone+1 {
			return fmt.Errorf("round %d leaves a gap", r.Seq)
		}
		for i := range r.Changed {
			r.Changed[i].Data = slices.Clone(r.Changed[i].Data)
		}
		e.rounds[r.Seq] = r
		return nil
	})
}

func (e *line) Read(ctx context.Context, seq int64) (r sharedlog.Round, err error) {
	err = e.do(ctx, "read", seq, func() error {
		var ok bool
		if r, ok = e.rounds[seq]; !ok {
			if seq <= e.gone {
				return sharedlog.ErrCompacted
			}
			return fmt.Errorf("round %d: %w", seq, fs.ErrNotExist)
		}
		if r.Schema > len(migrations) {
			return nil // as another version of the log would hand it over
		}
		return nil
	})
	return r, err
}

func (e *line) Latest(ctx context.Context) (s sharedlog.Snapshot, err error) {
	err = e.do(ctx, "latest", 0, func() error {
		if e.data == nil {
			return fs.ErrNotExist
		}
		s = e.snap
		return nil
	})
	return s, err
}

func (e *line) Restore(ctx context.Context, s sharedlog.Snapshot, file string) error {
	return e.do(ctx, "restore", s.Seq, func() error { return os.WriteFile(file, e.data, 0o600) })
}

func (e *line) Save(ctx context.Context, s sharedlog.Snapshot, file string) error {
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	return e.do(ctx, "save", s.Seq, func() error {
		if int64(len(data)) != int64(s.PageSize)*int64(s.Pages) {
			return errors.New("a snapshot has another size than it says")
		}
		e.saves++
		if s.Seq > e.snap.Seq {
			e.snap, e.data = s, data
		}
		return nil
	})
}

func (e *line) Compact(context.Context) error { return nil }

func (e *line) Objects() remote.Objects { return e.bucket.objects }

// forget removes the rounds that the snapshot has.
func (b *bucket) forget() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for b.gone < b.snap.Seq {
		b.gone++
		delete(b.rounds, b.gone)
	}
}

func openEnd(dir string, e *line, step func(string) error) (*Store, error) {
	return Open(dir, Options{Name: "test", Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Shared: e, step: step})
}

func joins(t testing.TB, b *bucket) (*Store, *line) {
	t.Helper()
	e := b.line()
	s, err := openEnd(t.TempDir(), e, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, e
}

func check(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// team is one drive of Ada on several computers. She has a token of her own on each.
type team struct {
	b      *bucket
	stores []*Store
	ends   []*line
	drives []api.Drive
	tokens []string
	drive  string
}

func newTeam(t testing.TB, n int) *team {
	t.Helper()
	g := &team{b: newBucket()}
	for i := range n {
		s, e := joins(t, g.b)
		g.stores, g.ends = append(g.stores, s), append(g.ends, e)
		if i == 0 {
			made, err := s.Setup(bg, "Ada", "computer 0")
			check(t, err)
			a, err := s.Account(made.Secret, "")
			check(t, err)
			info, err := a.CreateDrive(bg, "Work")
			check(t, err)
			g.drive = info.ID
			g.tokens = append(g.tokens, made.Secret)
		} else {
			users, err := s.People(bg)
			check(t, err)
			made, err := s.Issue(bg, users[0].ID, api.TokenRequest{Label: fmt.Sprint("computer ", i), Kind: api.DeviceToken})
			check(t, err)
			g.tokens = append(g.tokens, made.Secret)
		}
		g.drives = append(g.drives, g.on(t, s, i))
	}
	return g
}

func (g *team) on(t testing.TB, s *Store, i int) api.Drive {
	t.Helper()
	a, err := s.Account(g.tokens[i], "")
	check(t, err)
	d, err := a.Open(bg, g.drive)
	check(t, err)
	return d
}

// equalAll makes sure that all databases are sound and equal, page for page.
func equalAll(t testing.TB, stores ...*Store) {
	t.Helper()
	var first [][]byte
	var at place
	for i, s := range stores {
		check(t, s.Refresh(bg))
		check(t, s.apart(func(q *conn) error {
			var ok string
			if _, err := q.get(`PRAGMA integrity_check`, nil, &ok); err != nil || ok != "ok" {
				t.Fatalf("store %d is damaged: %s %v", i, ok, err)
			}
			now, err := q.place()
			check(t, err)
			is, err := q.shape()
			check(t, err)
			var pages [][]byte
			for pgno := uint32(1); pgno <= is.pages; pgno++ {
				data, err := q.rawPage(pgno, is.pageSize)
				check(t, err)
				pages = append(pages, data)
			}
			if i == 0 {
				first, at = pages, now
				return nil
			}
			if now != at || len(pages) != len(first) {
				t.Fatalf("store %d is at %v with %d pages, and the first at %v with %d", i, now, len(pages), at, len(first))
			}
			for j := range pages {
				if !samePage(uint32(j+1), pages[j], first[j]) {
					t.Fatalf("page %d of store %d differs", j+1, i)
				}
			}
			return nil
		}))
	}
}

func textOf(t testing.TB, d api.Drive, p string) string {
	t.Helper()
	e, err := d.Stat(bg, p)
	check(t, err)
	data, err := apitest.ReadAll(bg, d, e.ID, 0)
	check(t, err)
	return string(data)
}

func TestSharedConformance(t *testing.T) {
	t.Parallel()
	apitest.Run(t, apitest.GrantByID, func(t *testing.T) apitest.Open {
		b := newBucket()
		s, _ := joins(t, b)
		other, _ := joins(t, b)
		t.Cleanup(func() { equalAll(t, s, other) })
		return suite(s)
	})
}

// crowd keeps saving on a computer, so that others often have to run again.
func crowd(t *testing.T, s *Store) {
	check(t, s.write(bg, func(x *txn) error {
		return x.exec(`INSERT INTO users (id, name, admin, created) VALUES ('usr_crowd', 'Crowd', 1, 1)`)
	}))
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			case <-time.After(time.Duration(rand.IntN(40)) * time.Millisecond):
			}
			s.write(bg, func(x *txn) error {
				return x.exec(`INSERT INTO meta (key, value) VALUES ('crowd', ?1) ON CONFLICT DO UPDATE SET value = ?1`, i)
			})
		}
	}()
	t.Cleanup(func() { close(stop); <-done })
}

// Every way to write has to bear that its transaction runs again.
func TestSharedConformanceInACrowd(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T) *Store {
		b := newBucket()
		s, e := joins(t, b)
		e.hook(func(call string, _ int64) error {
			if call == "append" {
				time.Sleep(time.Millisecond)
			}
			return nil
		}, nil)
		other, _ := joins(t, b)
		t.Cleanup(func() { equalAll(t, s, other) })
		crowd(t, other)
		return s
	}
	t.Run("Drive", func(t *testing.T) {
		apitest.Run(t, apitest.GrantByID, func(t *testing.T) apitest.Open { return suite(start(t)) })
	})
	t.Run("Links", func(t *testing.T) {
		apitest.RunLinks(t, func(t *testing.T) apitest.Open { return suite(start(t)) })
	})
	t.Run("Draft", func(t *testing.T) {
		apitest.RunDraft(t, func(t *testing.T) apitest.Open {
			return onDrive(start(t), func(boss *Account, drive string) string {
				d, err := boss.CreateDraft(bg, drive, api.DraftRequest{Name: "try"})
				check(t, err)
				return d.ID
			})
		})
	})
}

func TestSharedAtTheSameTime(t *testing.T) {
	t.Parallel()
	g := newTeam(t, 3)
	for _, e := range g.ends {
		e.hook(func(string, int64) error { time.Sleep(time.Duration(rand.IntN(2000)) * time.Microsecond); return nil }, nil)
	}
	const each = 25
	var group sync.WaitGroup
	for i, d := range g.drives {
		for w := range 2 {
			group.Go(func() {
				for n := range each {
					body := fmt.Sprintf("computer %d writer %d file %d", i, w, n)
					ops := []api.Op{put(fmt.Sprintf("c%d/w%d/%d.txt", i, w, n), send(t, d, []byte(body))), put("all.txt", send(t, d, []byte(body)))}
					for _, op := range ops {
						op.OnConflict = api.Copy
						if _, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{op}}); err != nil {
							t.Error(err)
							return
						}
					}
				}
			})
		}
		// Readers see whole commits only.
		group.Go(func() {
			for range 50 {
				if _, err := d.Changes(bg, 0, 1000); err != nil {
					t.Error(err)
				}
			}
		})
	}
	group.Wait()
	equalAll(t, g.stores...)
	for i := range g.drives {
		for w := range 2 {
			for n := range each {
				if got := textOf(t, g.drives[(i+1)%3], fmt.Sprintf("c%d/w%d/%d.txt", i, w, n)); got != fmt.Sprintf("computer %d writer %d file %d", i, w, n) {
					t.Fatal(got)
				}
			}
		}
	}
}

// A computer that saves all the time leaves room for one that is slower.
func TestSharedGivesWay(t *testing.T) {
	t.Parallel()
	b := newBucket()
	fast, e := joins(t, b)
	slow, f := joins(t, b)
	delay := func(call string, _ int64) error { time.Sleep(20 * time.Millisecond); return nil }
	e.hook(delay, nil)
	f.hook(delay, nil)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				if _, err := fast.AddUser(bg, api.User{Name: fmt.Sprint("fast ", i)}); err != nil {
					t.Error(err)
					return
				}
			}
		}
	}()
	defer func() { close(stop); <-done }()
	for b.len() < 10 {
		time.Sleep(time.Millisecond)
	}
	for i := range 3 {
		start := time.Now()
		_, err := slow.AddUser(bg, api.User{Name: fmt.Sprint("slow ", i)})
		check(t, err)
		t.Log(time.Since(start))
	}
	// One whose work takes longer than the pauses of the other has to ask.
	start := time.Now()
	check(t, slow.write(bg, func(x *txn) error {
		time.Sleep(200 * time.Millisecond)
		return x.exec(`INSERT INTO meta (key, value) VALUES ('large', 1)`)
	}))
	t.Log(time.Since(start))
	if took := time.Since(start); took > 20*time.Second {
		t.Fatal("it took", took)
	}
	t.Log(b.len(), "rounds")
	check(t, fast.Refresh(bg))
	if n := count2(t, fast, "meta WHERE key = 'large'"); n != 1 {
		t.Fatal("it did not arrive")
	}
	if n := count2(t, fast, "meta WHERE key = 'turn'"); n != 0 {
		t.Fatal("others go on waiting")
	}
}

func TestSharedConflictAndUndo(t *testing.T) {
	t.Parallel()
	g := newTeam(t, 2)
	a, b := g.drives[0], g.drives[1]
	first := save(t, a, "plan.bin", 0, send(t, a, noise(2000)))
	check(t, g.stores[1].Refresh(bg))
	mine, theirs := noise(2000), noise(2000)
	save(t, a, "plan.bin", first.Rev, send(t, a, mine))
	// The other computer has not heard of that.
	r, err := b.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: "plan.bin", Base: first.Rev, Content: send(t, b, theirs), OnConflict: api.Copy}}})
	check(t, err)
	if r.Results[0].Copy == nil {
		t.Fatalf("no conflict copy: %+v", r)
	}
	check(t, g.stores[0].Refresh(bg))
	reads(t, a, first.ID, 0, mine)
	list, err := a.List(bg, api.ListOptions{})
	check(t, err)
	if len(list.Entries) != 2 {
		t.Fatalf("%+v", list)
	}
	// Undo here what was done there.
	_, err = history.Undo(bg, a, history.Selection{Seqs: []int64{r.Seq}}, history.Options{})
	check(t, err)
	check(t, g.stores[1].Refresh(bg))
	if list, err = b.List(bg, api.ListOptions{}); err != nil || len(list.Entries) != 1 {
		t.Fatalf("%+v %v", list, err)
	}
	equalAll(t, g.stores...)
}

func TestSharedAnswerLost(t *testing.T) {
	t.Parallel()
	for name, landed := range map[string]bool{"Landed": true, "Lost": false} {
		for _, crash := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/crash=%t", name, crash), func(t *testing.T) {
				g := newTeam(t, 2)
				s, d := g.stores[0], g.drives[0]
				content := send(t, d, []byte("hello"))
				req := api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{put("a.txt", content)}}
				var cut atomic.Bool
				down := func(call string, _ int64) error {
					if cut.Load() {
						return fmt.Errorf("%w: %w", sharedlog.ErrUnknown, errCable)
					}
					return nil
				}
				lose := func(call string, _ int64) error {
					if call == "append" {
						cut.Store(true)
						return sharedlog.ErrUnknown
					}
					return nil
				}
				if landed {
					g.ends[0].hook(down, lose)
				} else {
					g.ends[0].hook(func(call string, seq int64) error { return cmpErr(down(call, seq), lose(call, seq)) }, nil)
				}
				if _, err := d.Commit(bg, req); api.CodeOf(err) != api.CodeUnavailable {
					t.Fatal("an unknown result was told as known:", err)
				}
				if !s.Shared().Unknown {
					t.Fatal("it does not say that it does not know")
				}
				if crash {
					g.ends[0].dead.Store(true)
					next, err := openEnd(copyOf(t, s), g.b.line(), nil)
					check(t, err)
					defer next.Close()
					s, d = next, g.on(t, next, 0)
				} else {
					g.ends[0].hook(nil, nil)
				}
				first, err := d.Commit(bg, req)
				check(t, err)
				again, err := d.Commit(bg, req)
				check(t, err)
				if again.Seq != first.Seq {
					t.Fatal("a retry was a second commit")
				}
				equalAll(t, s, g.stores[1])
				page, err := g.drives[1].Changes(bg, 0, 100)
				check(t, err)
				if len(page.Changes) != 1 {
					t.Fatalf("%+v", page.Changes)
				}
			})
		}
	}
}

func cmpErr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}

// A server and an attached command must see complete settings and preserve
// each other's updates, even when the server already holds the round lock.
func TestSharedLocalSettingsWhileSaving(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	server := &Store{dir: dir, sh: &shared{}}
	attached := &Store{dir: dir, sh: &shared{}, attached: true}
	round, err := lockFile(filepath.Join(dir, sharedLock))
	check(t, err)
	defer unlock(round)
	check(t, server.changeLocal(func(all map[string]string) { all[computerKey] = "here" }))

	const updates = 24
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, s := range []*Store{server, attached} {
		wg.Go(func() {
			<-start
			for range updates {
				if err := s.changeLocal(func(all map[string]string) { all["changes"] += "x" }); err != nil {
					t.Error(err)
					return
				}
			}
		})
		for range 2 {
			wg.Go(func() {
				<-start
				for range 128 {
					all, err := s.readLocal()
					if err != nil || all[computerKey] != "here" {
						t.Errorf("reading computer ID: %q, %v", all[computerKey], err)
						return
					}
				}
			})
		}
	}
	close(start)
	wg.Wait()
	all, err := attached.readLocal()
	check(t, err)
	if got := len(all["changes"]); got != 2*updates {
		t.Fatalf("saved %d of %d updates", got, 2*updates)
	}
}

// copyOf is what a power cut or a kill leaves of a data folder.
func copyOf(t testing.TB, s *Store) string {
	t.Helper()
	dir := t.TempDir()
	names, err := os.ReadDir(s.dir)
	check(t, err)
	for _, f := range names {
		if !f.IsDir() && f.Name() != "lock" && f.Name() != sharedLock && f.Name() != localLock && !strings.HasSuffix(f.Name(), "-shm") {
			if err := quickCopy(filepath.Join(s.dir, f.Name()), filepath.Join(dir, f.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
		}
	}
	return dir
}

var errCrash = errors.New("crash")

func TestSharedCrashAtEveryStep(t *testing.T) {
	t.Parallel()
	for _, at := range []string{"committed", "not-appended", "appended", "applied"} {
		t.Run(at, func(t *testing.T) {
			g := newTeam(t, 2)
			e := g.b.line()
			var s *Store
			var left string
			var armed atomic.Bool
			s, err := openEnd(t.TempDir(), e, func(name string) error {
				if name != at || !armed.CompareAndSwap(true, false) {
					return nil
				}
				left = copyOf(t, s)
				e.dead.Store(true)
				return errCrash
			})
			check(t, err)
			defer s.Close()
			d := g.on(t, s, 0)
			req := api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{put("a.txt", send(t, d, []byte("hello")))}}
			if at == "not-appended" {
				check(t, s.Refresh(bg))
				var once sync.Once
				e.hook(func(call string, _ int64) error {
					if call == "append" {
						once.Do(func() { save(t, g.drives[1], "b.txt", 0, send(t, g.drives[1], []byte("other"))) })
					}
					return nil
				}, nil)
			}
			armed.Store(true)
			if _, err := d.Commit(bg, req); at != "applied" && err == nil {
				t.Fatal("a crash was not told")
			}
			if left == "" {
				t.Fatal("no crash")
			}
			next, err := openEnd(left, g.b.line(), nil)
			check(t, err)
			defer next.Close()
			d = g.on(t, next, 0)
			first, err := d.Commit(bg, req)
			check(t, err)
			if again, err := d.Commit(bg, req); err != nil || again.Seq != first.Seq {
				t.Fatal(again, err)
			}
			if got := textOf(t, d, "a.txt"); got != "hello" {
				t.Fatal(got)
			}
			equalAll(t, next, g.stores[0], g.stores[1])
			if files, _ := filepath.Glob(filepath.Join(left, "work-*")); len(files) > 3 {
				t.Fatal("the working copy of the crash is still there:", files)
			}
		})
	}
}

func TestSharedBeginsWithADrive(t *testing.T) {
	t.Parallel()
	for _, at := range []string{"", "blocks-sent", "committed", "appended", "applied", "dumped"} {
		t.Run("crash="+at, func(t *testing.T) {
			dir := t.TempDir()
			s, a, d := owned(t, dir, nil)
			big, small := noise(300<<10), noise(100)
			one, two := save(t, d, "big.bin", 0, send(t, d, big)), save(t, d, "small.bin", 0, send(t, d, small))
			check(t, s.SetSetting(bg, "share", "here"))
			info, _ := d.Info(bg)
			token := a.token
			check(t, s.Close())

			b := newBucket()
			if at != "" {
				if _, err := openEnd(dir, b.line(), func(name string) error {
					if name == at {
						return errCrash
					}
					return nil
				}); !errors.Is(err, errCrash) {
					t.Fatal(err)
				}
			}
			if at == "blocks-sent" || at == "committed" { // nothing is shared so far
				alone := open(t, dir)
				if v, err := alone.Setting(bg, "share"); err != nil || v != "here" {
					t.Fatal(v, err)
				}
				check(t, alone.Close())
			}
			s, err := openEnd(dir, b.line(), nil)
			check(t, err)
			defer s.Close()
			if v, err := s.Setting(bg, "share"); err != nil || v != "here" {
				t.Fatal(v, err)
			}
			other, _ := joins(t, b)
			if v, err := other.Setting(bg, "share"); err != nil || v != "" {
				t.Fatal("a setting of one computer came along:", v, err)
			}
			for _, s := range []*Store{s, other} {
				d, err := (&Account{s: s, token: token}).Open(bg, info.ID)
				check(t, err)
				reads(t, d, one.ID, 0, big)
				reads(t, d, two.ID, 0, small)
			}
			equalAll(t, s, other)
			check(t, s.Close())
			if _, err := Open(dir, Options{}); !errors.Is(err, errNoStorage) {
				t.Fatal("shared data was opened alone:", err)
			}
		})
	}
}

// The snapshot in the background can be the first one. A crash there leaves
// nothing in the storage either.
func TestSharedCrashInTheBackground(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, _, _ := owned(t, dir, nil)
	check(t, s.Close())
	b := newBucket()
	e := b.line()
	shared, dumped := make(chan struct{}), make(chan struct{})
	var asked atomic.Int32
	var once sync.Once
	e.hook(func(call string, _ int64) error {
		if call == "latest" && asked.Add(1) == 2 { // the first asks whether the storage is empty
			<-shared
		}
		return nil
	}, nil)
	_, err := openEnd(dir, e, func(name string) error {
		switch name {
		case "applied":
			close(shared)
			<-dumped
		case "dumped":
			once.Do(func() { close(dumped) })
			return errCrash
		}
		return nil
	})
	if !errors.Is(err, errCrash) || b.saves != 0 {
		t.Fatal(err, b.saves)
	}
}

func TestSharedRefusals(t *testing.T) {
	t.Parallel()
	b := newBucket()
	first, _ := joins(t, b)
	if n := pragma(t, first, "auto_vacuum"); n != 2 {
		t.Fatal("auto_vacuum is", n)
	}
	_, err := first.Setup(bg, "Ada", "x")
	check(t, err)

	dir := t.TempDir()
	s, _, _ := owned(t, dir, nil)
	check(t, s.Close())
	if _, err := openEnd(dir, b.line(), nil); err == nil || !strings.Contains(err.Error(), "does not mix the two") {
		t.Fatal(err)
	}
	s = open(t, dir) // nothing happened to it
	check(t, s.Close())

	check(t, first.Close())
	if _, err := openEnd(first.dir, newBucket().line(), nil); err == nil || !strings.Contains(err.Error(), "other data") {
		t.Fatal(err)
	}
	if _, err := OpenReplica(first.dir, ReplicaOptions{Replace: true}); err == nil {
		t.Fatal("shared data became a copy of a server")
	}

	third, _ := joins(t, b)
	if _, _, err := third.NewCopyCode(bg); err == nil {
		t.Fatal("a follower of shared data")
	}
}

// Of two computers that bring data to one empty storage, one keeps its data.
func TestSharedTwoBegin(t *testing.T) {
	t.Parallel()
	b := newBucket()
	var dirs [2]string
	for i := range dirs {
		dirs[i] = t.TempDir()
		s, _, _ := owned(t, dirs[i], nil)
		check(t, s.Close())
	}
	arrived := make(chan struct{}, 2)
	both := make(chan struct{})
	go func() { <-arrived; <-arrived; close(both) }()
	var stores [2]*Store
	var errs [2]error
	var group sync.WaitGroup
	for i := range dirs {
		group.Go(func() {
			e := b.line()
			e.hook(func(call string, _ int64) error {
				if call == "append" {
					arrived <- struct{}{}
					<-both
				}
				return nil
			}, nil)
			stores[i], errs[i] = openEnd(dirs[i], e, nil)
		})
	}
	group.Wait()
	if (errs[0] == nil) == (errs[1] == nil) {
		t.Fatal(errs)
	}
	for i := range dirs {
		if errs[i] == nil {
			check(t, stores[i].Close())
			continue
		}
		s := open(t, dirs[i]) // alone, with all it had
		if n := count2(t, s, "drives"); n != 1 {
			t.Fatal(n)
		}
		check(t, s.Close())
	}
}

func count2(t testing.TB, s *Store, table string) (n int) {
	t.Helper()
	check(t, s.read(bg, func(q *conn) error { _, err := q.get(`SELECT COUNT(*) FROM `+table, nil, &n); return err }))
	return n
}

func pragma(t testing.TB, s *Store, name string) (n int) {
	t.Helper()
	check(t, s.read(bg, func(q *conn) error { _, err := q.get(`PRAGMA `+name, nil, &n); return err }))
	return n
}

func TestSharedOffline(t *testing.T) {
	t.Parallel()
	g := newTeam(t, 2)
	d := g.drives[0]
	save(t, d, "a.txt", 0, send(t, d, []byte("one")))
	content := send(t, d, []byte("two"))
	g.ends[0].hook(func(string, int64) error { return errCable }, nil)
	if _, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{put("b.txt", content)}}); api.CodeOf(err) != api.CodeUnavailable {
		t.Fatal(err)
	}
	if got := textOf(t, d, "a.txt"); got != "one" {
		t.Fatal(got)
	}
	if !g.stores[0].Shared().Offline {
		t.Fatal("it does not say that it is offline")
	}
	// It also opens like that.
	check(t, g.stores[0].Close())
	e := g.b.line()
	e.hook(func(string, int64) error { return errCable }, nil)
	s, err := openEnd(g.stores[0].dir, e, nil)
	check(t, err)
	defer s.Close()
	d = g.on(t, s, 0)
	if got := textOf(t, d, "a.txt"); got != "one" {
		t.Fatal(got)
	}
	save(t, g.drives[1], "c.txt", 0, send(t, g.drives[1], []byte("three")))
	e.hook(nil, nil)
	save(t, d, "b.txt", 0, content)
	if got := textOf(t, d, "c.txt"); got != "three" {
		t.Fatal(got)
	}
	equalAll(t, s, g.stores[1])
}

func TestSharedWakesWatchers(t *testing.T) {
	t.Parallel()
	g := newTeam(t, 2)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	info, err := g.drives[1].Info(bg)
	check(t, err)
	seqs, err := g.drives[1].(*Drive).Watch(ctx, info.Seq)
	check(t, err)
	save(t, g.drives[0], "a.txt", 0, send(t, g.drives[0], []byte("hello")))
	if seq, ok := <-seqs; !ok || seq != info.Seq+1 {
		t.Fatal(seq, ok)
	}
	// A computer that is signed out elsewhere loses its stream here.
	a, err := g.stores[0].Account(g.tokens[0], "")
	check(t, err)
	_, err = a.RevokeToken(bg, g.drives[1].(*Drive).by.token)
	check(t, err)
	for ok := true; ok; {
		_, ok = <-seqs
	}
	if ctx.Err() != nil {
		t.Fatal("the stream went on")
	}
	if _, err := g.drives[1].Info(bg); api.CodeOf(err) != api.CodeUnauthorized {
		t.Fatal(err)
	}
}

// What is only read, looked at or refused is nobody else's business.
func TestSharedQuiet(t *testing.T) {
	t.Parallel()
	g := newTeam(t, 2)
	d := g.drives[0].(*Drive)
	save(t, d, "a.txt", 0, send(t, d, []byte("hello")))
	save(t, d, "b.txt", 0, send(t, d, []byte("hello")))
	check(t, d.SawSteering(bg, 1))
	before := g.b.len()
	for range 5 {
		_, err := g.stores[0].Account(g.tokens[0], "")
		check(t, err)
		textOf(t, d, "a.txt")
		check(t, d.SawSteering(bg, 1))
		check(t, g.stores[0].SetSetting(bg, "share", "everybody"))
		if _, err := d.by.EndsWith(bg, d.by.token); err != nil {
			t.Fatal(err)
		}
		if err := d.by.RenameDrive(bg, "nothing", "x"); err == nil {
			t.Fatal("renamed")
		}
		time.Sleep(3 * pollIdle / 5)
	}
	if now := g.b.len(); now != before {
		t.Fatalf("%d rounds for nothing", now-before)
	}
	save(t, d, "c.txt", 0, send(t, d, []byte("hello")))
	var used *time.Time
	check(t, g.stores[1].Refresh(bg))
	tokens, err := g.drives[1].(*Drive).by.Tokens(bg)
	check(t, err)
	for _, token := range tokens {
		if token.ID == d.by.token {
			used = token.LastUsed
		}
	}
	if used == nil {
		t.Fatal("the last use of a token never arrives")
	}
}

func TestSharedAttached(t *testing.T) {
	t.Parallel()
	g := newTeam(t, 2)
	s, d := g.stores[0], g.drives[0]
	save(t, d, "a.txt", 0, send(t, d, []byte("hello")))

	reader, err := Attach(s.dir, Options{})
	check(t, err)
	defer reader.Close()
	people, err := reader.People(bg)
	check(t, err)
	if _, err := reader.AddUser(bg, api.User{Name: "Eve"}); api.CodeOf(err) != api.CodeUnavailable {
		t.Fatal(err)
	}

	beside, err := Attach(s.dir, Options{Shared: g.b.line()})
	check(t, err)
	defer beside.Close()
	var group sync.WaitGroup
	group.Go(func() {
		for i := range 10 {
			if _, err := beside.AddUser(bg, api.User{Name: fmt.Sprint("beside ", i)}); err != nil {
				t.Error(err)
			}
		}
	})
	group.Go(func() {
		for i := range 10 {
			save(t, d, fmt.Sprintf("%d.txt", i), 0, send(t, d, []byte("hello")))
		}
	})
	group.Go(func() {
		for i := range 10 {
			if _, err := g.stores[1].AddUser(bg, api.User{Name: fmt.Sprint("away ", i)}); err != nil {
				t.Error(err)
			}
		}
	})
	group.Wait()
	equalAll(t, s, g.stores[1], beside)
	if now, err := s.People(bg); err != nil || len(now) != len(people)+20 {
		t.Fatal(len(now), err)
	}
}

func TestSharedAfterCompaction(t *testing.T) {
	t.Parallel()
	g := newTeam(t, 2)
	d := g.drives[0]
	check(t, g.stores[1].Close())
	for i := range 20 {
		save(t, d, fmt.Sprintf("%d.bin", i), 0, send(t, d, noise(20<<10)))
	}
	g.stores[0].sh.saving.Lock()
	err := g.stores[0].snapshot(bg)
	g.stores[0].sh.saving.Unlock()
	check(t, err)
	g.b.forget()
	save(t, d, "last.txt", 0, send(t, d, []byte("hello")))
	s, err := openEnd(g.stores[1].dir, g.b.line(), nil)
	check(t, err)
	defer s.Close()
	other := g.on(t, s, 1)
	if got := textOf(t, other, "last.txt"); got != "hello" {
		t.Fatal(got)
	}
	save(t, other, "back.txt", 0, send(t, other, []byte("hello")))
	third, _ := joins(t, g.b)
	equalAll(t, g.stores[0], s, third)
}

func TestSharedUpgrade(t *testing.T) {
	now := migrations
	defer func() { migrations = now }()
	g := newTeam(t, 2)
	save(t, g.drives[0], "a.txt", 0, send(t, g.drives[0], []byte("hello")))
	check(t, g.stores[1].Refresh(bg))
	check(t, g.stores[1].Close())
	// Three connections made ready for the old tables learn of the new ones.
	third, _ := joins(t, g.b)

	g.stores[0].Close()
	migrations = append(slices.Clone(now), `CREATE TABLE extra (a TEXT); INSERT INTO extra SELECT id FROM drives`)
	up, err := openEnd(g.stores[0].dir, g.b.line(), nil)
	check(t, err)
	defer up.Close()
	if n := count2(t, up, "extra"); n != 1 {
		t.Fatal(n)
	}
	save(t, g.on(t, up, 0), "b.txt", 0, send(t, g.on(t, up, 0), []byte("hello")))
	equalAll(t, up, third)
	rounds := g.b.len()
	again, err := openEnd(g.stores[1].dir, g.b.line(), nil)
	check(t, err)
	equalAll(t, up, again)
	if g.b.len() != rounds {
		t.Fatal("it was upgraded twice")
	}
	check(t, again.Close())
	third.Close()
}

func TestSharedOlderVersion(t *testing.T) {
	g := newTeam(t, 2)
	save(t, g.drives[0], "a.txt", 0, send(t, g.drives[0], []byte("hello")))
	check(t, g.stores[1].Refresh(bg))
	g.b.mu.Lock()
	// The next round is of a newer version.
	next := g.b.rounds[int64(len(g.b.rounds))]
	next.Seq, next.Schema = next.Seq+1, len(migrations)+1
	_, last, _ := strings.Cut(next.Nonce, "/")
	next.Nonce = "rnd_newer/" + strings.TrimSuffix(next.Nonce, "/"+last)
	g.b.rounds[next.Seq] = next
	g.b.mu.Unlock()
	d := g.drives[1]
	_, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMkdir, Path: "x"}}})
	if api.CodeOf(err) != api.CodeUnavailable || !strings.Contains(err.Error(), "Update Bonito") {
		t.Fatal(err)
	}
	if got := textOf(t, d, "a.txt"); got != "hello" {
		t.Fatal(got)
	}
	if !g.stores[1].Shared().Newer {
		t.Fatal("it does not say so")
	}
}

func TestSharedSnapshotsNowAndThen(t *testing.T) {
	old, bytes := snapRounds, snapBytes
	defer func() { snapRounds, snapBytes = old, bytes }()
	snapRounds, snapBytes = 5, 1<<40
	g := newTeam(t, 2)
	for i := range 60 {
		d := g.drives[i%2]
		save(t, d, fmt.Sprintf("%d.txt", i), 0, send(t, d, []byte("hello")))
	}
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		g.b.mu.Lock()
		saves, seq := g.b.saves, g.b.snap.Seq
		g.b.mu.Unlock()
		if saves >= 2 && seq > 10 {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("%d snapshots, the last of %d", saves, seq)
		}
	}
	third, _ := joins(t, g.b)
	equalAll(t, g.stores[0], g.stores[1], third)
	for _, s := range g.stores {
		check(t, s.Close())
	}
}

// Another computer's clock does not turn the order of the history around.
func TestSharedClocks(t *testing.T) {
	t.Parallel()
	g := newTeam(t, 1)
	e := g.b.line()
	slow, err := Open(t.TempDir(), Options{Shared: e, Now: func() time.Time { return time.Now().Add(-5 * time.Minute) }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	check(t, err)
	defer slow.Close()
	save(t, g.drives[0], "a.txt", 0, send(t, g.drives[0], []byte("hello")))
	d := g.on(t, slow, 0)
	check(t, slow.Refresh(bg))
	save(t, d, "b.txt", 0, send(t, d, []byte("hello")))
	page, err := d.Changes(bg, 0, 10)
	check(t, err)
	if len(page.Changes) != 2 || page.Changes[1].Time.Before(page.Changes[0].Time) {
		t.Fatalf("%+v", page.Changes)
	}
}
