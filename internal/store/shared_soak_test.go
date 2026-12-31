package store

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"hash"
	"hash/fnv"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/cryptotest"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/history"
	"github.com/bonito-labs/drive/internal/remote"
	"github.com/bonito-labs/drive/internal/sharedlog"
)

// The soak runs whole computers against one storage and does to them at random
// what can happen: failures, lost and late answers, crashes, power cuts, damage,
// full storage and weeks away. Then all has to be calm for a while, and nothing
// that was acknowledged may be missing.
//
//	go test ./internal/store -run TestSharedSoak -soak 50 -soak-seed 1000 -timeout 60m
//
// A seed gives the same plan each time, and nearly always the same run: all
// chance comes from the seed, one thread runs everything, and goroutines that
// take turns are kept apart by sleeping. What stays is that the system answers
// for files when it likes, which can swap two goroutines. The trace printed at
// the end is equal for two runs that did the same.
var (
	soakRuns  = flag.Int("soak", 0, "how many long runs of TestSharedSoak to do instead of the short ones")
	soakSeed  = flag.Uint64("soak-seed", 1, "the first seed of TestSharedSoak")
	soakSteps = flag.Int("soak-steps", 150, "how many steps a phase of a long run has")
	soakLog   = flag.Bool("soak-log", false, "print each step of TestSharedSoak")
)

func TestSharedSoak(t *testing.T) {
	before := noSync
	defer func() { noSync = before }()
	noSync = true // the power cuts here take what would not be synced
	vars := []*time.Duration{&pollEvery, &pollIdle, &settleFor, &settleLate, &lastWait, &compactEvery, &snapAge}
	was := []time.Duration{}
	for _, v := range vars {
		was = append(was, *v)
	}
	rounds, size := snapRounds, snapBytes
	defer func() {
		for i, v := range vars {
			*v = was[i]
		}
		snapRounds, snapBytes = rounds, size
	}()
	pollEvery, pollIdle, settleFor, settleLate, lastWait = 2*time.Second, 30*time.Second, 15*time.Second, 3*time.Second, 2*time.Second
	// Locks do not mix with the time of synctest, so the plan does what these would.
	compactEvery, snapAge, snapRounds, snapBytes = 1<<50, 1<<60, 1<<40, 1<<60

	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	pick, first := anyTime, migrations[0]
	defer func() { anyTime, migrations[0] = pick, first }()
	migrations[0] = strings.ReplaceAll(first, "lower(hex(randomblob(8)))", "'soak'")
	now := migrations
	forget := func() { schemas.Delete(len(now) + 1) } // another test has other tables in that version
	forget()
	defer func() { migrations = now; forget() }()

	runs, phases, steps := 3, 2, 60
	if *soakRuns > 0 {
		runs, phases, steps = *soakRuns, 4, *soakSteps
	}
	var ops atomic.Int64
	t.Run("run", func(t *testing.T) {
		for i := range runs {
			seed := *soakSeed + uint64(i)
			t.Run(fmt.Sprint("seed=", seed), func(t *testing.T) {
				dir := t.TempDir()
				cryptotest.SetGlobalRandom(t, seed)
				times := rand.New(rand.NewPCG(seed, 8))
				var mu sync.Mutex
				anyTime = func(most time.Duration) time.Duration {
					mu.Lock()
					defer mu.Unlock()
					return time.Duration(times.Int64N(int64(most)))
				}
				migrations = now
				synctest.Test(t, func(t *testing.T) {
					w := newSoak(t, seed, dir)
					w.run(phases, steps)
					ops.Add(int64(w.ops))
				})
			})
		}
	})
	t.Log(runs, "runs with", ops.Load(), "operations")
}

// soak is the world that the computers share.
type soak struct {
	t      *testing.T
	random *rand.Rand // of the plan
	dir    string
	b      *remote.Memory
	pcs    []*soakPC
	secret string
	drive  string
	born   int64 // the round that made the drive
	mixed  bool  // some computers have an older Bonito
	full   atomic.Bool
	offset atomic.Int64 // what jumps have added to the clock
	ops    int
	names  int
	sizes  int // how many of the sizes of files are used now
	stats  map[string]int

	traceMu sync.Mutex
	trace   hash.Hash64 // of all that happened, to compare two runs of a seed
	moment  []string    // what was said at the present time

	lateMu sync.Mutex
	late   []func() // changes that reach the storage long after everyone gave up

	mu       sync.Mutex
	deeds    []*deed
	versions []version
	old      map[string]string // the history as the last check saw it
	broken   map[string]bool   // hashes of blocks whose object was damaged
	rubbish  map[int64]bool    // rounds that were damaged and that some computer may lack
}

// deed is a change that somebody asked for.
type deed struct {
	key     string
	what    string
	data    []byte
	do      func(d api.Drive) (int64, error) // may be done again on any computer
	done    bool
	refused bool
	denied  bool // it was always said that nothing was saved
	seq     int64
	slot    int       // its place among those that are asked for at once
	first   time.Time // when it was asked for, by a clock that is right
	last    time.Time // when it was asked for again
	all     []int64   // where it was acknowledged
	tries   []string
}

// spread is how far the clocks of two computers here can be apart, and so how
// much sooner a key may go.
const spread = 5 * day

func (w *soak) time() time.Time { return time.Now().Add(time.Duration(w.offset.Load())) }

// late says that the answer to a change may be forgotten by now. Who asks again
// then can get it a second time.
func (m *deed) late(at time.Time) bool { return at.Sub(m.first) > keyLife-spread }

func (m *deed) String() string {
	return fmt.Sprintf("%s %s, asked for at %s:\n\t%s\n", m.what, m.key, m.first.Format(time.DateTime), strings.Join(m.tries, "\n\t"))
}

type version struct {
	id   string
	rev  int64
	data []byte
}

const (
	calm = iota
	flaky
	awful
	away
)

// soakPC is a computer, and what happens on its way to the storage.
type soakPC struct {
	w    *soak
	n    int
	dir  string
	skew time.Duration
	s    *Store
	way  *soakWay
	mode atomic.Int32

	old     bool // it has the older Bonito until it is updated
	fragile bool // it alone may have a round that is damaged in the storage
	crash   atomic.Value
	copied  atomic.Value
}

func (c *soakPC) now() time.Time {
	return time.Now().Add(time.Duration(c.w.offset.Load()) + c.skew)
}

type soakWay struct {
	c     *soakPC
	seed  uint64
	mu    sync.Mutex
	at    time.Time
	calls map[string]int // since then
	dead  atomic.Bool
}

// chance is what decides over one call. The order of calls for different names
// at the same time makes no difference.
func (y *soakWay) chance(name string) *rand.Rand {
	y.mu.Lock()
	defer y.mu.Unlock()
	if now := time.Now().Truncate(10 * time.Microsecond); !now.Equal(y.at) {
		y.at = now
		clear(y.calls)
	}
	if name != "" {
		y.calls[name]++
	}
	return rand.New(rand.NewPCG(y.seed, digest(fmt.Sprint(name, y.at.UnixNano(), y.calls[name]))))
}

// steady leaves out of a name what two runs of a seed do not share: the first
// chunk of a database has a counter of SQLite.
func steady(name string) string {
	if sum, ok := strings.CutPrefix(name, "chunks/"); ok && len(sum) > 64 {
		return "chunks/" + sum[64:]
	}
	return name
}

var errAway = fmt.Errorf("%w: no connection", remote.ErrUnavailable)

// do lets a call go through, or fails before or after it took effect. Only those
// for changes and large files take time: the others are made while a lock is
// held, and the time of synctest stands still for who waits for one.
func (y *soakWay) do(ctx context.Context, name string, change bool, fn func() error) error {
	slow := strings.HasPrefix(name, "log/") || strings.HasPrefix(name, "parts/") || strings.HasPrefix(name, blockFolder)
	if y.c.mode.Load() == away || y.dead.Load() {
		return errAway
	}
	name = steady(name)
	// Several of these are made at once, and the first that fails stops the
	// others. So all fail, or none.
	several := strings.HasPrefix(name, "chunks/") && name != "chunks/" || strings.HasPrefix(name, "snapshots/") && name != "snapshots/" && !change
	of := name
	if several {
		of = ""
	}
	random := y.chance(of)
	if slow {
		time.Sleep(time.Duration(1e6 + random.Int64N(40e6)))
	}
	if !several {
		y.c.w.say("      pc%d %s", y.c.n, name)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %w", remote.ErrUnavailable, err)
	}
	odds := 0
	switch y.c.mode.Load() {
	case flaky:
		odds = 3
	case awful:
		odds = 25
	}
	if y.c.mode.Load() == away || y.dead.Load() { // by now
		return errAway
	}
	if random.IntN(100) >= odds {
		return fn()
	}
	switch kind := random.IntN(8); {
	case kind < 3 || several:
		return errAway
	case kind < 6:
		if err := fn(); err != nil {
			return err
		}
		return errAway
	case kind == 6 && change:
		y.c.w.lateMu.Lock()
		defer y.c.w.lateMu.Unlock()
		y.c.w.late = append(y.c.w.late, func() { fn() })
		return errAway
	default: // no answer
		if slow {
			select {
			case <-ctx.Done():
			case <-time.After(time.Minute):
			}
		}
		return errAway
	}
}

func (y *soakWay) store(ctx context.Context, name string, fn func() error) error {
	return y.do(ctx, name, true, func() error {
		if y.c.w.full.Load() {
			return remote.ErrFull
		}
		return fn()
	})
}

func (y *soakWay) Create(ctx context.Context, name string, data []byte) error {
	data = bytes.Clone(data)
	return y.store(ctx, name, func() error { return y.c.w.b.Create(bg, name, data) })
}

func (y *soakWay) Put(ctx context.Context, name string, data []byte) error {
	data = bytes.Clone(data)
	return y.store(ctx, name, func() error { return y.c.w.b.Put(bg, name, data) })
}

func (y *soakWay) Get(ctx context.Context, name string, offset, length int64) (r io.ReadCloser, err error) {
	err = y.do(ctx, name, false, func() error { r, err = y.c.w.b.Get(bg, name, offset, length); return err })
	return r, err
}

func (y *soakWay) Size(ctx context.Context, name string) (n int64, err error) {
	err = y.do(ctx, name, false, func() error { n, err = y.c.w.b.Size(bg, name); return err })
	return n, err
}

func (y *soakWay) Delete(ctx context.Context, name string) error {
	return y.do(ctx, name, true, func() error { return y.c.w.b.Delete(bg, name) })
}

func (y *soakWay) List(ctx context.Context, prefix, after string, fn func(remote.Object) error) error {
	var all []remote.Object
	if err := y.do(ctx, prefix, false, func() error {
		return y.c.w.b.List(bg, prefix, after, func(o remote.Object) error { all = append(all, o); return nil })
	}); err != nil {
		return err
	}
	for _, o := range all {
		if err := fn(o); err != nil {
			return err
		}
	}
	return nil
}

func newSoak(t *testing.T, seed uint64, dir string) *soak {
	w := &soak{
		t: t, random: rand.New(rand.NewPCG(seed, 7)), dir: dir, b: remote.NewMemory(), stats: map[string]int{}, sizes: 5, trace: fnv.New64a(),
		old: map[string]string{}, broken: map[string]bool{}, rubbish: map[int64]bool{},
	}
	skews := []time.Duration{0, 20 * time.Second, -time.Hour, 3 * 24 * time.Hour, -40 * time.Hour}
	for i := range 3 + w.random.IntN(2) {
		c := &soakPC{w: w, n: i, skew: skews[w.random.IntN(len(skews))], old: w.mixed}
		w.pcs = append(w.pcs, c)
		w.begin(c)
		if i == 0 {
			made, err := c.s.Setup(bg, "Ada", "laptop")
			check(t, err)
			w.secret = made.Secret
			a, err := c.s.Account(w.secret, "")
			check(t, err)
			info, err := a.CreateDrive(bg, "Work")
			check(t, err)
			w.drive, w.born = info.ID, c.s.Shared().Seq
			if w.mixed = w.random.IntN(2) == 0; w.mixed {
				check(t, c.s.Close()) // the data has the older tables
				migrations = append(slices.Clone(migrations), `ALTER TABLE drives ADD COLUMN extra TEXT NOT NULL DEFAULT 'new'; CREATE TABLE extra (a TEXT); INSERT INTO extra SELECT id FROM drives`)
				c.old = true
				if !w.open(c) {
					t.Fatal("it does not open again")
				}
			}
		}
	}
	return w
}

// endMoment adds to the trace what was said at one time, in any order.
func (w *soak) endMoment() {
	slices.Sort(w.moment)
	fmt.Fprintln(w.trace, w.moment)
	w.moment = nil
}

func (w *soak) say(format string, args ...any) {
	line := fmt.Sprintf("%s "+format, append([]any{time.Now().Format("02 15:04:05.000000000")}, args...)...)
	w.traceMu.Lock()
	defer w.traceMu.Unlock()
	if len(w.moment) > 0 && w.moment[0][:21] != line[:21] {
		w.endMoment()
	}
	w.moment = append(w.moment, line)
	if *soakLog {
		w.t.Log(line)
	}
}

// begin gives a computer a new data folder.
func (w *soak) begin(c *soakPC) {
	w.names++
	c.dir = filepath.Join(w.dir, fmt.Sprintf("%d-%d", c.n, w.names))
	check(w.t, os.MkdirAll(c.dir, 0o700))
	c.fragile = false
	for try := 0; !w.open(c); try++ { // without a good snapshot it needs the others
		if try == 4 {
			w.t.Fatalf("pc%d cannot join in quiet times", c.n)
		}
		c.old = c.old && !slices.ContainsFunc(w.pcs, func(o *soakPC) bool { return !o.old })
		w.helpers()
	}
}

type soakLogger struct{ c *soakPC }

func (l soakLogger) Write(p []byte) (int, error) {
	l.c.w.say("    pc%d %s", l.c.n, bytes.TrimSpace(p))
	return len(p), nil
}

// open reports whether it worked. Without the storage it may not.
func (w *soak) open(c *soakPC) bool {
	// The reserve for a full disk would be 64 MiB each time.
	check(w.t, os.MkdirAll(filepath.Join(c.dir, reserveFolder), 0o700))
	for i := range reserveFiles {
		check(w.t, os.WriteFile(reserveName(c.dir, i), nil, 0o600))
	}
	tables := 0
	if c.old {
		tables = len(migrations) - 1
	}
	c.way = &soakWay{c: c, seed: w.random.Uint64(), calls: map[string]int{}}
	c.crash.Store("")
	c.copied.Store("")
	// The program can begin without the storage, but the log itself cannot.
	mode := c.mode.Swap(calm)
	l, err := sharedlog.Open(bg, c.way, sharedlog.Options{Now: c.now})
	c.mode.Store(mode)
	if err == nil {
		c.s, err = Open(c.dir, Options{Shared: l, Now: c.now, Log: slog.New(slog.NewTextHandler(soakLogger{c}, nil)), trustClock: true, step: c.step, tables: tables})
	}
	if err != nil {
		c.s = nil
		w.say("pc%d does not open: %v", c.n, err)
		return false
	}
	return true
}

// pause lets one goroutine after the other go on, always in the same order. A
// sleep ends only when all others wait for something.
func (c *soakPC) pause(name string) error {
	switch name {
	case "ready":
		time.Sleep(time.Duration(10*c.n + 1))
	case "woken":
		time.Sleep(time.Duration(10*c.n + 5))
	case "saving":
		time.Sleep(time.Duration(10*c.n + 8))
	}
	return nil
}

// step is where a crash can happen on the writer.
func (c *soakPC) step(name string) error {
	c.pause(name)
	if at, _ := c.crash.Load().(string); at == "" || at != name {
		return nil
	}
	c.leave()
	return errCrash
}

// leave notes what is on the disk now, which is all that a crash leaves. It runs
// on the writer.
func (c *soakPC) leave() {
	if c.copied.Load() != "" {
		return
	}
	c.way.dead.Store(true)
	dir := c.dir + "x"
	os.MkdirAll(dir, 0o700)
	filepath.WalkDir(c.dir, func(name string, d fs.DirEntry, err error) error {
		rest, _ := filepath.Rel(c.dir, name)
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if rest == "index" || rest == reserveFolder {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dir, rest), 0o700)
		}
		if data, err := os.ReadFile(name); err == nil && !strings.HasSuffix(rest, "-shm") {
			return os.WriteFile(filepath.Join(dir, rest), data, 0o600)
		}
		return nil
	})
	c.copied.Store(dir)
}

// die ends a computer that crashed. With power it may lose what was not synced.
func (w *soak) die(c *soakPC, power bool) {
	if c.s == nil {
		return
	}
	synced := int64(-1)
	c.s.call(bg, func() error {
		c.leave()
		// SQLite syncs its log before it moves a page to the database.
		if shm, err := os.ReadFile(filepath.Join(c.dir, databaseFile+"-shm")); err == nil && len(shm) > 132 {
			moved := max(binary.NativeEndian.Uint32(shm[96:]), binary.NativeEndian.Uint32(shm[128:]))
			synced = 32 + int64(moved)*(24+4096)
		}
		return nil
	})
	dir := c.copied.Load().(string)
	c.s.Close()
	c.s = nil
	wal := filepath.Join(dir, databaseFile+"-wal")
	if info, err := os.Stat(wal); power && err == nil && synced >= 0 && info.Size() > synced {
		keep := synced + w.random.Int64N(info.Size()-synced+1)
		w.say("pc%d loses %d of %d bytes", c.n, info.Size()-keep, info.Size())
		check(w.t, os.Truncate(wal, keep))
	}
	os.RemoveAll(c.dir)
	c.dir = dir
}

func (w *soak) run(phases, steps int) {
	t := w.t
	defer func() {
		for _, c := range w.pcs {
			if c.s != nil {
				if err := c.s.Close(); err != nil && !t.Failed() {
					t.Error(err)
				}
			}
			os.RemoveAll(c.dir)
		}
	}()
	for phase := range phases {
		for range steps {
			w.ops++
			w.act()
			if t.Failed() {
				return
			}
		}
		w.settle()
		w.verify(phase == phases-1)
		w.say("phase %d is done", phase)
	}
	w.garbage()
	w.endMoment()
	t.Log("ops", w.ops, "deeds", len(w.deeds), "versions", len(w.versions), w.stats, "trace", fmt.Sprintf("%x", w.trace.Sum64()))
}

func (w *soak) pick() *soakPC { return w.pcs[w.random.IntN(len(w.pcs))] }

func (w *soak) act() {
	c := w.pick()
	if c.s == nil {
		if w.random.IntN(3) == 0 {
			w.say("open pc%d", c.n)
			w.open(c)
		}
		return
	}
	if c.old && w.random.IntN(map[bool]int{false: 60, true: 10}[c.s.Shared().Newer]) == 0 {
		w.update(c)
		return
	}
	step := w.random.IntN(100)
	switch {
	case step < 45:
		w.say("change on pc%d", c.n)
		w.change(c)
	case step < 50:
		w.burst()
	case step < 54:
		w.again(c)
	case step < 58:
		w.readSome(c, 3)
	case step < 64:
		c.mode.Store(int32([]int{calm, flaky, flaky, awful, away}[w.random.IntN(5)]))
		w.say("pc%d is in mode %d", c.n, c.mode.Load())
	case step < 66:
		w.full.Store(!w.full.Load() && w.random.IntN(2) == 0)
		w.say("full: %v", w.full.Load())
	case step < 70:
		d := time.Duration(w.random.Int64N(int64(3 * time.Minute)))
		w.say("%v go by", d)
		time.Sleep(d)
	case step < 77:
		by := []time.Duration{time.Hour, 4 * time.Hour, day, 8 * day, 10 * day}[w.random.IntN(5)]
		w.say("the clocks go on by %v", by)
		w.offset.Add(int64(by))
	case step < 83:
		w.tidy(c)
	case step < 84:
		w.tidyAll()
	case step < 87:
		w.say("clean on pc%d", c.n)
		c.s.Clean(bg)
		c.s.shared().mend(bg)
		w.stats["clean"]++
	case step < 90:
		w.crash(c)
	case step < 92:
		w.say("restart pc%d", c.n)
		c.s.Close()
		c.s = nil
		w.open(c)
		w.stats["restart"]++
	case step < 93:
		w.loseFolder(c)
	case step < 94:
		w.behind(c)
	case step < 96:
		w.damage()
	case step < 97:
		w.command(c)
	default:
		w.lateMu.Lock()
		late := w.late
		w.late = nil
		w.lateMu.Unlock()
		w.random.Shuffle(len(late), func(i, j int) { late[i], late[j] = late[j], late[i] })
		w.say("%d late changes arrive", len(late))
		for _, fn := range late {
			fn()
		}
		w.stats["late"] += len(late)
	}
}

// update gives a computer the newer Bonito. Its first start changes the data for
// everybody, and those with the older one can then only read what they have.
func (w *soak) update(c *soakPC) {
	w.say("update pc%d, others did before: %v", c.n, c.s.Shared().Newer)
	if got := pragma(w.t, c.s, "user_version"); got != c.s.tables() {
		w.t.Errorf("pc%d took tables of version %d, which it does not know", c.n, got)
	}
	check(w.t, c.s.Close())
	c.s, c.old = nil, false
	w.open(c)
	w.stats["update"]++
}

// tidy does what the program does each hour, and saves a snapshot at times.
func (w *soak) tidy(c *soakPC) {
	if w.random.IntN(3) > 0 {
		w.say("snapshot on pc%d", c.n)
		w.saving(c, func() error { return c.s.snapshot(bg) })
		w.stats["snapshot"]++
	}
	for range 1 + w.random.IntN(3) {
		w.hour(c)
		w.offset.Add(int64(time.Duration(1+w.random.IntN(4)) * time.Hour))
	}
}

// tidyAll has all computers save snapshots and remove old ones side by side.
func (w *soak) tidyAll() {
	w.say("all tidy at once")
	var group sync.WaitGroup
	for _, c := range w.pcs {
		if c.s != nil {
			group.Go(func() {
				time.Sleep(time.Duration(c.n) * time.Microsecond)
				w.saving(c, func() error { return c.s.snapshot(bg) })
				c.s.sh.log.Compact(bg)
			})
		}
	}
	group.Wait()
	w.stats["tidy together"]++
}

// behind lets the others go on and forget old rounds while one computer is away,
// which then saves without knowing of any of that.
func (w *soak) behind(c *soakPC) {
	w.say("pc%d falls behind", c.n)
	mode := c.mode.Swap(calm)
	c.s.Refresh(bg)
	c.mode.Store(away)
	others := func(fn func(o *soakPC)) {
		for _, o := range w.pcs {
			if o != c && o.s != nil {
				fn(o)
			}
		}
	}
	save := func(o *soakPC) { w.saving(o, func() error { return o.s.snapshot(bg) }) }
	if w.random.IntN(2) == 0 {
		others(func(o *soakPC) { w.change(o); save(o) })
		w.offset.Add(int64(8 * day))
		// It asks which rounds are gone, and a moment later there are more.
		c.mode.Store(calm)
		c.s.sh.log.Latest(bg)
		c.mode.Store(away)
		others(func(o *soakPC) { save(o); w.hour(o) })
		w.stats["just behind"]++
	} else {
		for range 3 {
			others(func(o *soakPC) {
				w.change(o)
				save(o)
				w.hour(o)
				w.offset.Add(int64(4 * time.Hour))
				w.hour(o)
			})
			w.offset.Add(int64(8 * day))
		}
		w.stats["behind"]++
	}
	c.mode.Store(calm)
	w.change(c)
	c.mode.Store(mode)
}

func (w *soak) hour(c *soakPC) {
	w.say("an hour on pc%d", c.n)
	if err := c.s.sh.log.Compact(bg); err != nil {
		w.say("compact: %v", err)
	}
	w.saving(c, nil)
	if err := c.s.snapshotIfDue(bg, true); err != nil {
		w.say("needed snapshot: %v", err)
	}
	w.stats["compact"]++
}

// saving waits without the lock for a snapshot that began with the start, since
// time stands still for a goroutine that waits for a lock.
func (w *soak) saving(c *soakPC, fn func() error) {
	for !c.s.sh.saving.TryLock() {
		time.Sleep(10 * time.Millisecond)
	}
	defer c.s.sh.saving.Unlock()
	if fn != nil {
		if err := fn(); err != nil {
			w.say("snapshot: %v", err)
		}
	}
}

// command is another process on a computer, which saves something beside the server.
func (w *soak) command(c *soakPC) {
	w.say("a command on pc%d", c.n)
	beside := &soakPC{w: w, n: c.n + len(w.pcs)}
	s, err := Attach(c.dir, Options{Shared: c.s.sh.log, Now: c.now, Log: slog.New(slog.NewTextHandler(soakLogger{c}, nil)), trustClock: true, step: beside.pause, tables: c.s.opt.tables})
	if errors.Is(err, ErrOtherVersion) && c.s.Shared().Upgrade {
		return // the tables are still the old ones
	}
	if err != nil {
		w.t.Errorf("a command on pc%d: %v", c.n, err)
		return
	}
	beside.s = s
	beside.mode.Store(c.mode.Load())
	beside.copied.Store("")
	var group sync.WaitGroup
	if d := w.on(c, w.drive); d != nil {
		if m := w.plan(d); m != nil {
			group.Go(func() { w.try(m, beside) })
		}
	}
	w.change(c)
	group.Wait()
	check(w.t, s.Close())
	w.stats["command"]++
}

func (w *soak) crash(c *soakPC) {
	power := w.random.IntN(3) == 0 && !c.fragile
	at := []string{"", "committed", "not-appended", "appended", "applied"}[w.random.IntN(5)]
	w.say("crash of pc%d at %q, power %v", c.n, at, power)
	if at != "" {
		c.crash.Store(at)
		w.change(c)
	}
	w.die(c, power)
	w.open(c)
	w.stats["crash "+at]++
}

// loseFolder replaces a computer by a new one.
func (w *soak) loseFolder(c *soakPC) {
	if c.fragile || c.mode.Load() != calm || w.full.Load() || len(w.rubbish) > 0 {
		return
	}
	w.say("pc%d is lost and a new one joins", c.n)
	c.s.Close()
	os.RemoveAll(c.dir)
	w.begin(c)
	w.stats["new computer"]++
}

// damage makes one object unusable, as long as somebody can put things right.
func (w *soak) damage() {
	kind := []string{"log/", "chunks/", "snapshots/", blockFolder}[w.random.IntN(4)]
	var names []string
	check(w.t, w.b.List(bg, kind, "", func(o remote.Object) error { names = append(names, o.Name); return nil }))
	if len(names) == 0 {
		return
	}
	slices.SortStableFunc(names, func(a, b string) int { return strings.Compare(steady(a), steady(b)) })
	name := names[w.random.IntN(len(names))]
	switch kind {
	case blockFolder:
		hash, _, _ := parseBlockName(name)
		w.broken[hash] = true
	case "log/":
		name = names[len(names)-1-w.random.IntN(min(3, len(names)))]
		var seq int64
		fmt.Sscanf(name, "log/%d", &seq)
		has := 0
		for _, c := range w.pcs {
			if c.s != nil && c.s.Shared().Seq >= seq && c.s.Shared().Problem == "" {
				has++
			}
		}
		if has == 0 {
			return
		}
		for _, c := range w.pcs {
			c.fragile = c.fragile || c.s != nil && c.s.Shared().Seq >= seq
		}
		w.rubbish[seq] = true
	}
	data := []byte("rubbish")
	if w.random.IntN(2) == 0 {
		r, err := w.b.Get(bg, name, 0, -1)
		check(w.t, err)
		data, _ = io.ReadAll(r)
		data[w.random.IntN(len(data))] ^= 1 << w.random.IntN(8)
	}
	check(w.t, w.b.Put(bg, name, data))
	w.say("damaged %s", steady(name))
	w.stats["damaged "+kind]++
}

// on returns nil on a computer that lost the drive in a power cut and could not
// get it back yet.
func (w *soak) on(c *soakPC, drive string) api.Drive {
	if c.s.Shared().Seq < w.born {
		return nil
	}
	a, err := c.s.Account(w.secret, "")
	if err != nil {
		w.t.Errorf("pc%d does not know the token: %v", c.n, err)
		return nil
	}
	d, err := a.Open(bg, drive)
	if err != nil {
		w.t.Errorf("pc%d does not have the drive: %v", c.n, err)
		return nil
	}
	return d
}

func (w *soak) content() []byte {
	w.names++
	size := []int{20, 3000, 30000, 100 << 10, 300 << 10}[w.random.IntN(w.sizes)]
	data := make([]byte, size)
	fill := rand.NewChaCha8([32]byte{byte(w.names), byte(w.names >> 8), byte(w.names >> 16), 1})
	fill.Read(data)
	return append(data, fmt.Sprintf("content %d", w.names)...)
}

func (w *soak) path() string {
	return fmt.Sprintf("%c/%d.bin", 'a'+w.random.IntN(4), w.random.IntN(12))
}

func (w *soak) change(c *soakPC) {
	d := w.on(c, w.drive)
	if d == nil {
		return
	}
	if w.random.IntN(8) == 0 {
		w.draft(c)
		return
	}
	if w.random.IntN(8) == 0 {
		w.undo(c, d)
		return
	}
	if m := w.plan(d); m != nil {
		w.try(m, c)
	}
}

// plan makes up a change from what a computer shows now.
func (w *soak) plan(d api.Drive) *deed {
	m := &deed{key: api.NewKey(), denied: true, first: w.time()}
	var op api.Op
	list, err := d.List(bg, api.ListOptions{Recursive: true})
	if err != nil {
		w.t.Error("a list fails:", err)
		return nil
	}
	var files []api.Entry
	for _, e := range list.Entries {
		if e.Kind == api.File {
			files = append(files, e)
		}
	}
	m.what = "put"
	switch kind := w.random.IntN(10); {
	case kind < 5 || len(files) == 0:
		op = api.Op{Kind: api.OpPut, Path: w.path(), OnConflict: api.Copy}
		for _, e := range files {
			if e.Path == op.Path {
				op.ID, op.Path, op.Base = e.ID, "", e.Rev
			}
		}
		m.data = w.content()
	case kind < 6:
		m.what = "move"
		e := files[w.random.IntN(len(files))]
		op = api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: w.path()}
	case kind < 7:
		m.what = "delete"
		e := list.Entries[w.random.IntN(len(list.Entries))]
		op = api.Op{Kind: api.OpDelete, ID: e.ID, Base: e.Rev}
	case kind < 8:
		m.what = "mkdir"
		w.names++
		op = api.Op{Kind: api.OpMkdir, Path: fmt.Sprintf("a/new %d", w.names)}
	default:
		m.what = "restore"
		if gone, err := d.List(bg, api.ListOptions{Deleted: true}); err == nil && len(gone.Entries) > 0 && w.random.IntN(2) == 0 {
			e := gone.Entries[w.random.IntN(len(gone.Entries))]
			op = api.Op{Kind: api.OpRestore, ID: e.ID, Base: e.Rev}
			break
		}
		e := files[w.random.IntN(len(files))]
		past, err := d.History(bg, api.HistoryOptions{ID: e.ID, Limit: 50})
		if err != nil || len(past.Changes) == 0 {
			return nil
		}
		op = api.Op{Kind: api.OpRestore, ID: e.ID, Base: e.Rev, RestoreRev: past.Changes[w.random.IntN(len(past.Changes))].Entry.Rev}
	}
	m.do = func(d api.Drive) (int64, error) {
		op := op
		if m.data != nil {
			var err error
			if op.Content, err = api.Upload(bg, d, bytes.NewReader(m.data)); err != nil {
				return 0, err
			}
			time.Sleep(time.Duration(100*m.slot) * time.Nanosecond) // else two that were told at once are in any order
		}
		r, err := d.Commit(bg, api.CommitRequest{Key: m.key, Message: m.key, Ops: []api.Op{op}})
		if err != nil {
			return 0, err
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		if one := r.Results[0]; m.data != nil && one.Outcome == api.Applied {
			w.versions = append(w.versions, version{one.Entry.ID, one.Entry.Rev, m.data})
		} else if m.data != nil && one.Outcome == api.Copied {
			w.versions = append(w.versions, version{one.Copy.ID, one.Copy.Rev, m.data})
		} else if one.Outcome == api.Unchanged {
			return 0, nil
		}
		return r.Seq, nil
	}
	return m
}

// try asks for a change and notes the answer.
func (w *soak) try(m *deed, c *soakPC) {
	d := w.on(c, w.drive)
	if d == nil {
		return
	}
	asked := w.time()
	m.last = asked
	seq, err := m.do(d)
	w.mu.Lock()
	defer w.mu.Unlock()
	m.tries = append(m.tries, fmt.Sprintf("pc%d after %v: %d %v", c.n, asked.Sub(m.first), seq, err))
	if !slices.Contains(w.deeds, m) {
		w.deeds = append(w.deeds, m)
	}
	w.say("  %s %s on pc%d: %d %v", m.what, m.key, c.n, seq, err)
	if err != nil && c.copied.Load() != "" { // nobody is there to get the answer
		m.denied = false
		return
	}
	if err == nil {
		if m.done && m.seq != seq {
			w.stats["made again"]++
			if !m.late(asked) {
				w.t.Errorf("it was %d and now %d: %v", m.seq, seq, m)
			}
		}
		if m.done, m.seq = true, seq; seq > 0 {
			m.all = append(m.all, seq)
		}
		w.stats[m.what]++
		return
	}
	switch api.CodeOf(err) {
	case api.CodeUnavailable, api.CodeFull, api.CodeInternal, api.CodeMissing:
		if api.CodeOf(err) == api.CodeInternal {
			w.t.Errorf("%s fails inside: %v", m.what, err)
		}
		if !strings.Contains(err.Error(), "nothing was saved") {
			m.denied = false
		}
		w.stats["no answer"]++
	default:
		// A draft is removed some time after it was dropped, and its answers are not looked for then.
		dropped := m.what == "accept" && api.CodeOf(err) == api.CodeNotFound && asked.Sub(m.first) > purgeAfter-spread
		if m.done && !m.late(asked) && !dropped {
			w.t.Errorf("it was done and is refused now: %v", m)
		}
		m.refused = !m.done
		w.stats["refused"]++
	}
}

// again asks once more for a change, also for one that was acknowledged, as a
// program does that did not get the answer.
func (w *soak) again(c *soakPC) {
	var left []*deed
	done := w.random.IntN(2) == 0
	for _, m := range w.deeds {
		if m.done == done && !m.refused {
			left = append(left, m)
		}
	}
	if len(left) > 0 {
		w.try(left[w.random.IntN(len(left))], c)
	}
}

// burst lets all computers save at the same time.
func (w *soak) burst() {
	w.say("all save at once")
	type one struct {
		c *soakPC
		m *deed
	}
	var all []one
	for _, c := range w.pcs {
		if c.s == nil {
			continue
		}
		for i := range 3 {
			if w.sizes = 5; i > 0 {
				w.sizes = 3 // two uploads can wait for one lock
			}
			if d := w.on(c, w.drive); d != nil {
				if m := w.plan(d); m != nil {
					m.slot = len(all) + 1
					all = append(all, one{c, m})
				}
			}
		}
	}
	w.sizes = 5
	var group sync.WaitGroup
	for i, o := range all {
		group.Go(func() {
			time.Sleep(time.Duration(i) * time.Microsecond)
			w.try(o.m, o.c)
		})
	}
	group.Wait()
	w.stats["burst"]++
}

func (w *soak) undo(c *soakPC, d api.Drive) {
	info, err := d.Info(bg)
	if err != nil || info.Seq < 3 {
		return
	}
	seq := info.Seq - w.random.Int64N(min(5, info.Seq))
	_, err = history.Undo(bg, d, history.Selection{Seqs: []int64{seq}}, history.Options{})
	w.say("undo %d on pc%d: %v", seq, c.n, err)
	if err == nil {
		w.stats["undo"]++
	}
}

func (w *soak) draft(c *soakPC) {
	a, err := c.s.Account(w.secret, "")
	check(w.t, err)
	drafts, err := a.Drafts(bg, w.drive)
	if err != nil {
		w.t.Error("drafts:", err)
		return
	}
	if len(drafts) == 0 || len(drafts) < 3 && w.random.IntN(3) == 0 {
		w.names++
		_, err := a.CreateDraft(bg, w.drive, api.DraftRequest{Name: fmt.Sprint("draft ", w.names)})
		w.say("draft on pc%d: %v", c.n, err)
		return
	}
	pick := drafts[w.random.IntN(len(drafts))]
	switch w.random.IntN(6) {
	case 0:
		err = a.DropDraft(bg, pick.ID)
		w.say("drop a draft on pc%d: %v", c.n, err)
	case 1:
		_, err = a.UpdateDraft(bg, pick.ID)
		w.say("update a draft on pc%d: %v", c.n, err)
	case 2:
		review, err := a.ReviewDraft(bg, pick.ID)
		if err != nil {
			return
		}
		m := &deed{key: api.NewKey(), what: "accept", denied: true, first: w.time()}
		m.do = func(d api.Drive) (int64, error) {
			on := d.(*Drive).s
			a, err := on.Account(w.secret, "")
			if err != nil {
				return 0, err
			}
			got, err := a.AcceptDraft(bg, pick.ID, api.AcceptRequest{Key: m.key, Seq: review.Seq, Base: review.Base, Message: m.key})
			return got.Seq, err
		}
		w.try(m, c)
	default:
		d, err := a.Open(bg, pick.ID)
		if api.CodeOf(err) == api.CodeNotFound {
			return // another computer dropped it just now
		} else if err != nil {
			w.t.Error("open a draft:", err)
			return
		}
		if m := w.plan(d); m != nil {
			seen := len(w.versions)
			_, err := m.do(d) // drafts can go, so nobody looks for it later
			w.versions = w.versions[:seen]
			w.say("%s in a draft on pc%d: %v", m.what, c.n, err)
			w.stats["in a draft"]++
		}
	}
}

// readSome reads versions that were acknowledged. What comes back is right, and
// only a block that was damaged may be missing.
func (w *soak) readSome(c *soakPC, n int) {
	d := w.on(c, w.drive)
	if d == nil {
		return
	}
	info, err := d.Info(bg)
	if err != nil {
		w.t.Error("info:", err)
		return
	}
	for range n {
		if len(w.versions) == 0 {
			return
		}
		w.read(c, d, info.Seq, w.versions[w.random.IntN(len(w.versions))], false)
	}
}

func (w *soak) read(c *soakPC, d api.Drive, seq int64, v version, must bool) {
	if v.rev > seq && !must {
		return // it is behind
	}
	got, err := apitest.ReadAll(bg, d, v.id, v.rev)
	hurt := false
	for i := 0; i < len(v.data); i += api.BlockSize {
		hurt = hurt || w.broken[api.HashBlock(v.data[i:min(len(v.data), i+api.BlockSize)])]
	}
	switch {
	case err == nil && !bytes.Equal(got, v.data):
		w.t.Errorf("pc%d has other content for %s at %d", c.n, v.id, v.rev)
	case err != nil && !hurt && (must || api.CodeOf(err) != api.CodeUnavailable && c.mode.Load() == calm):
		w.t.Errorf("pc%d cannot read %s at %d: %v", c.n, v.id, v.rev, err)
	}
	w.stats["read"]++
}

// settle ends all trouble and waits until everybody knows everything.
func (w *soak) settle() {
	w.say("settle")
	w.full.Store(false)
	for _, c := range w.pcs {
		c.mode.Store(calm)
	}
	for _, c := range w.pcs {
		for try := 0; c.s == nil; try++ {
			if try == 10 {
				w.t.Fatalf("pc%d never opens again", c.n)
			}
			if !w.open(c) {
				w.helpers()
			}
		}
	}
	for _, c := range w.pcs {
		if c.old && slices.ContainsFunc(w.pcs, func(o *soakPC) bool { return !o.old }) {
			w.update(c)
		}
	}
	w.catchUp(w.pcs...)
	// A damaged round matters until a snapshot has it.
	if snap, err := w.pcs[0].s.sh.log.Latest(bg); err == nil {
		maps.DeleteFunc(w.rubbish, func(seq int64, _ bool) bool { return seq <= snap.Seq })
	}
	for _, c := range w.pcs {
		c.fragile = len(w.rubbish) > 0
	}
	// Some changes are given up instead.
	for _, m := range slices.Clone(w.deeds) {
		for try := 0; !m.done && !m.refused && (try > 0 || w.random.IntN(4) > 0); try++ {
			if try == 5 {
				w.t.Fatalf("%s %s never gets an answer", m.what, m.key)
			}
			w.try(m, w.pick())
		}
	}
}

func (w *soak) catchUp(pcs ...*soakPC) {
	for try := 0; ; try++ {
		var problem error
		for _, c := range pcs {
			if err := c.s.Refresh(bg); err != nil {
				problem = fmt.Errorf("pc%d, which is at %d: %w", c.n, c.s.Shared().Seq, err)
			}
		}
		if problem == nil {
			return
		}
		if try == 6 {
			w.t.Fatal("the storage works, and a computer does not recover: ", problem)
		}
		w.say("not yet: %v", problem)
		time.Sleep(leapEvery + time.Second)
		w.helpers()
	}
}

// helpers is the next hour on every computer.
func (w *soak) helpers() {
	w.offset.Add(int64(time.Hour))
	for _, c := range w.pcs {
		if c.s != nil {
			w.hour(c)
		}
	}
}

func (w *soak) verify(all bool) {
	stores := []*Store{}
	for _, c := range w.pcs {
		stores = append(stores, c.s)
	}
	for try := 0; ; try++ { // a cleaner may write meanwhile
		places := map[int64]bool{}
		for _, s := range stores {
			check(w.t, s.Refresh(bg))
		}
		for _, s := range stores {
			places[s.Shared().Seq] = true
		}
		if len(places) == 1 {
			break
		} else if try == 10 {
			w.t.Fatal("they never come to the same round")
		}
	}
	equalAll(w.t, stores...)

	now := map[string]string{}
	type made struct {
		seq int64
		at  time.Time
	}
	times := map[string][]made{}
	c := w.pick()
	d := w.on(c, w.drive)
	check(w.t, c.s.read(bg, func(q *conn) error {
		return q.each(`SELECT seq, time, message, (SELECT group_concat(id || n || op || path || size || hex(COALESCE(cid, ''))) FROM changes x WHERE x.drive = c.drive AND x.seq = c.seq) FROM commits c WHERE drive = ?`,
			[]any{d.(*Drive).n}, func(rows *sql.Rows) (bool, error) {
				var seq, at int64
				var message string
				var changed sql.NullString
				err := rows.Scan(&seq, &at, &message, &changed)
				now[fmt.Sprint(seq)] = fmt.Sprint(at, message, changed.String)
				times[message] = append(times[message], made{seq, time.Unix(0, at)})
				return true, err
			})
	}))
	for seq, was := range w.old {
		if now[seq] != was {
			w.t.Errorf("history changed at %s:\n%s\n%s", seq, was, now[seq])
		}
	}
	w.old = maps.Clone(now)
	for _, m := range w.deeds {
		at := times[m.key]
		slices.SortFunc(at, func(a, b made) int { return cmp.Compare(a.seq, b.seq) })
		for i := 1; i < len(at); i++ {
			if apart := at[i].at.Sub(at[i-1].at); apart < keyLife-spread {
				w.t.Errorf("it was done at %d and again %v later at %d: %v", at[i-1].seq, apart, at[i].seq, m)
			}
		}
		for _, seq := range m.all {
			if !slices.ContainsFunc(at, func(one made) bool { return one.seq == seq }) {
				w.t.Errorf("it was acknowledged as %d, and the history has it at %v: %v", seq, at, m)
			}
		}
		switch {
		case m.refused && !m.late(m.last) && len(at) > 0:
			w.t.Errorf("it was refused and is there at %v: %v", at, m)
		case !m.done && !m.refused && m.denied && len(at) > 0:
			w.t.Errorf("it is there at %v after an answer that nothing was saved: %v", at, m)
		}
	}
	// What was given up for good is not looked at again.
	w.deeds = slices.DeleteFunc(w.deeds, func(m *deed) bool { return !m.done })
	info, err := d.Info(bg)
	check(w.t, err)
	if !all {
		w.readSome(c, 20)
		return
	}
	// A new computer has nothing but the storage.
	fresh := &soakPC{w: w, n: len(w.pcs), old: w.pcs[0].old}
	w.begin(fresh)
	defer func() { fresh.s.Close(); os.RemoveAll(fresh.dir) }()
	w.catchUp(fresh)
	equalAll(w.t, append(stores, fresh.s)...)
	d = w.on(fresh, w.drive)
	for _, v := range w.versions {
		w.read(fresh, d, info.Seq, v, true)
	}
}

// garbage lets some weeks go by and looks at what stays.
func (w *soak) garbage() {
	w.lateMu.Lock()
	late := w.late
	w.late = nil
	w.lateMu.Unlock()
	for _, fn := range late {
		fn()
	}
	for range 9 {
		w.offset.Add(int64(5 * day))
		for _, c := range w.pcs {
			check(w.t, c.s.Refresh(bg))
			if m := w.plan(w.on(c, w.drive)); m != nil {
				w.try(m, c)
			}
		}
		c := w.pick()
		_, err := c.s.Clean(bg)
		check(w.t, err)
		w.saving(c, func() error { err = c.s.snapshot(bg); return err })
		check(w.t, err)
		for range 2 {
			for _, c := range w.pcs {
				check(w.t, c.s.sh.log.Compact(bg))
			}
			w.offset.Add(int64(4 * time.Hour))
		}
	}
	count := map[string]int{}
	chunks := map[string]bool{}
	check(w.t, w.b.List(bg, "", "", func(o remote.Object) error {
		dir, _, _ := strings.Cut(o.Name, "/")
		if strings.HasSuffix(o.Name, ".draft") || strings.HasSuffix(o.Name, ".bad") {
			dir = o.Name[strings.LastIndex(o.Name, "."):]
		}
		count[dir]++
		chunks[o.Name] = true
		return nil
	}))
	w.stats["objects left"] = len(chunks)
	limits := map[string]int{"log": 130, "snapshots": 5, "floor": 2, ".draft": 0, ".bad": 0, "wanted": 0, "parts": 60, "bonito.json": 1}
	for dir, n := range count {
		if most, ok := limits[dir]; ok && n > most {
			w.t.Errorf("%d objects stay in %s", n, dir)
		}
	}
	s := w.pcs[0].s
	check(w.t, s.Refresh(bg))
	known, sweep := map[string]bool{}, int64(0)
	check(w.t, s.read(bg, func(q *conn) error {
		if _, err := q.get(`SELECT COALESCE((SELECT value FROM meta WHERE key = 'sweep'), 0)`, nil, &sweep); err != nil {
			return err
		}
		return q.each(`SELECT name FROM named UNION SELECT name FROM dropped`, nil, func(rows *sql.Rows) (bool, error) {
			var name string
			err := rows.Scan(&name)
			known[name] = true
			return true, err
		})
	}))
	for name := range chunks {
		if _, made, ok := parseBlockName(name); ok && !known[name] && made < sweep-2 {
			w.t.Errorf("nobody needs %s", name)
		}
	}
	for _, c := range w.pcs {
		for _, pattern := range []string{"*.tmp", "*.restoring"} {
			if left, _ := filepath.Glob(filepath.Join(c.dir, pattern)); len(left) > 0 {
				w.t.Errorf("pc%d keeps %s", c.n, left)
			}
		}
		if left, _ := filepath.Glob(filepath.Join(c.dir, workPrefix+"*.db")); len(left) > 1 {
			w.t.Errorf("pc%d keeps %s", c.n, left)
		}
	}
}
