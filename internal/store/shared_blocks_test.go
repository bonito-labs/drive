package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/remote"
)

const day = 24 * time.Hour

// hooked is a bucket in memory with hooks that tests can change.
type hooked struct {
	*remote.Memory
	mu            sync.Mutex
	before, after func(call, name string) error
}

func newHooked() *hooked {
	b := &hooked{Memory: remote.NewMemory()}
	run := func(hook *func(call, name string) error) func(context.Context, string, string) error {
		return func(_ context.Context, call, name string) error {
			b.mu.Lock()
			fn := *hook
			b.mu.Unlock()
			if fn == nil {
				return nil
			}
			return fn(call, name)
		}
	}
	b.Before, b.After = run(&b.before), run(&b.after)
	return b
}

// once runs fn the first time that call is made, before or after it.
func (b *hooked) once(hook *func(call, name string) error, want string, fn func(name string) error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	*hook = func(call, name string) error {
		if call != want {
			return nil
		}
		b.mu.Lock()
		*hook = nil
		b.mu.Unlock()
		return fn(name)
	}
}

func (b *hooked) always(hook *func(call, name string) error, fn func(call, name string) error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	*hook = fn
}

func (b *hooked) names(t testing.TB) []string {
	t.Helper()
	var all []string
	if err := b.List(bg, blockFolder, "", func(o remote.Object) error { all = append(all, o.Name); return nil }); err != nil {
		t.Fatal(err)
	}
	return all
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// computers are two that share a log and a bucket.
type computers struct {
	*clock
	b      *hooked
	s      [2]*Store
	d      [2]api.Drive
	secret string
}

func newComputers(t *testing.T) *computers {
	t.Helper()
	c := &computers{clock: &clock{at: time.Now()}, b: newHooked()}
	log := newBucket()
	log.objects = c.b.Memory
	// Internal errors hide their cause from clients. Keep it in the test output.
	logger := slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelError}))
	var id string
	for i := range c.s {
		s, err := Open(t.TempDir(), Options{Shared: log.line(), Log: logger.With("computer", i), Now: c.now, trustClock: true})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		c.s[i] = s
		if i == 0 {
			made, err := s.Setup(bg, "Ada", "laptop")
			if err != nil {
				t.Fatal(err)
			}
			c.secret = made.Secret
			info, err := s.signedIn(t, made.Secret).CreateDrive(bg, "Work")
			if err != nil {
				t.Fatal(err)
			}
			id = info.ID
		}
		if c.d[i], err = s.signedIn(t, c.secret).Open(bg, id); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func (c *computers) clean(t testing.TB, i int) {
	t.Helper()
	if err := c.s[i].Refresh(bg); err != nil {
		t.Error(err)
	}
	if _, err := c.s[i].Clean(bg); err != nil {
		t.Error(err)
	}
}

// add lets time pass for both, who have heard of each other.
func (c *computers) add(d time.Duration) {
	for _, s := range c.s {
		s.Refresh(bg)
	}
	c.clock.add(d)
}

// meet lets both have what either did.
func (c *computers) meet(t testing.TB) {
	t.Helper()
	for _, s := range c.s {
		if err := s.Refresh(bg); err != nil {
			t.Fatal(err)
		}
	}
}

// settle lets more time pass than any garbage stays.
func (c *computers) settle(t testing.TB) {
	t.Helper()
	for i := range 8 {
		c.add(8 * day)
		c.clean(t, i%2)
	}
}

// sound reads everything from the bucket itself.
func (c *computers) sound(t testing.TB) {
	t.Helper()
	c.meet(t)
	got, err := c.s[0].Verify(bg, true)
	if err != nil || len(got.Problems) > 0 {
		t.Fatalf("%+v %v", got, err)
	}
}

// resend saves content as programs do, sending what is missing once more.
func resend(d api.Drive, path string, base int64, data []byte) (api.Entry, error) {
	for try := 0; ; try++ {
		content, err := api.Upload(bg, d, strings.NewReader(string(data)))
		if err != nil {
			return api.Entry{}, err
		}
		r, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: path, Base: base, Content: content}}})
		if err == nil {
			return r.Results[0].Entry, nil
		} else if api.CodeOf(err) != api.CodeMissing || try == 3 {
			return api.Entry{}, err
		}
	}
}

func mustPut(t testing.TB, d api.Drive, path string, base int64, data []byte) api.Entry {
	t.Helper()
	e, err := resend(d, path, base, data)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestSharedBlocksConform(t *testing.T) {
	t.Parallel()
	apitest.Run(t, apitest.GrantByID, func(t *testing.T) apitest.Open {
		s := newComputers(t).s[0]
		s.now = time.Now // it orders some lists
		return suite(s)
	})
}

func TestSharedBlocksAreStoredOnce(t *testing.T) {
	t.Parallel()
	c := newComputers(t)
	data := noise(200 << 10)
	e := mustPut(t, c.d[0], "a.bin", 0, data)
	c.meet(t)
	reads(t, c.d[1], e.ID, 0, data)
	mustPut(t, c.d[1], "b.bin", 0, data)
	if names := c.b.names(t); len(names) != 1 {
		t.Fatal(names)
	}
	// Both find it missing and send it. One of the two objects goes at once.
	more := noise(200 << 10)
	c.b.once(&c.b.after, "put", func(string) error {
		mustPut(t, c.d[1], "c.bin", 0, more)
		return nil
	})
	mustPut(t, c.d[0], "d.bin", 0, more)
	if names := c.b.names(t); len(names) != 2 {
		t.Fatal(names)
	}
	c.settle(t)
	c.sound(t)
}

func TestSharedBlockExpiresBeforeItsCommit(t *testing.T) {
	t.Parallel()
	c := newComputers(t)
	data := noise(200 << 10)
	content := send(t, c.d[0], data)
	c.add(uploadLife + day)
	c.clean(t, 1)
	_, err := c.d[0].Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: "a.bin", Content: content}}})
	if api.CodeOf(err) != api.CodeMissing {
		t.Fatal(err)
	}
	mustPut(t, c.d[0], "a.bin", 0, data)
	c.settle(t)
	c.sound(t)
	if names := c.b.names(t); len(names) != 1 {
		t.Fatal(names)
	}
}

// One computer sees a block and says that it has it, while another removes it.
func TestSharedBlockGoesWhileItIsSentAgain(t *testing.T) {
	t.Parallel()
	c := newComputers(t)
	data := noise(200 << 10)
	send(t, c.d[0], data)
	c.add(uploadLife + day)
	c.b.once(&c.b.after, "size", func(string) error {
		c.clean(t, 1)
		return nil
	})
	if err := c.d[0].PutBlock(bg, api.HashBlock(data), data); err != nil {
		t.Fatal(err)
	}
	if names := c.b.names(t); len(names) != 2 {
		t.Fatal("the block was not sent again:", names)
	}
	save(t, c.d[0], "a.bin", 0, &api.Content{Size: int64(len(data)), Blocks: []string{api.HashBlock(data)}})
	c.settle(t)
	c.sound(t)
	if names := c.b.names(t); len(names) != 1 {
		t.Fatal(names)
	}
}

// A computer decides to delete, sleeps, and deletes when others use the block again.
func TestSharedDeleteThatComesLate(t *testing.T) {
	t.Parallel()
	for _, orphan := range []bool{false, true} {
		c := newComputers(t)
		data := noise(200 << 10)
		if orphan {
			c.b.once(&c.b.after, "put", func(string) error { return remote.ErrUnavailable })
			if err := c.d[0].PutBlock(bg, api.HashBlock(data), data); api.CodeOf(err) != api.CodeUnavailable {
				t.Fatal(err)
			}
			c.clean(t, 1)
			c.add(8 * day)
			c.clean(t, 1)
			c.add(8 * day)
		} else {
			send(t, c.d[0], data)
			c.add(uploadLife + day)
			c.clean(t, 1)
			c.add(droppedLife + day)
		}
		before := len(c.b.names(t))
		late := false
		c.b.once(&c.b.before, "delete", func(string) error {
			late = true
			mustPut(t, c.d[0], "a.bin", 0, data)
			return nil
		})
		c.clean(t, 1)
		if names := c.b.names(t); before != 1 || !late || len(names) != 1 {
			t.Fatal(orphan, before, late, names)
		}
		c.sound(t)
	}
}

// An upload sleeps between the bucket and the database until its object is taken
// for garbage.
func TestSharedUploadThatIsRecordedLate(t *testing.T) {
	t.Parallel()
	for sweeps := range 5 {
		c := newComputers(t)
		data := noise(200 << 10)
		var first string
		c.b.once(&c.b.after, "put", func(name string) error {
			first = name
			for range sweeps {
				c.clean(t, 1)
				c.add(8 * day)
			}
			return nil
		})
		mustPut(t, c.d[0], "a.bin", 0, data)
		names := c.b.names(t)
		if len(names) != 1 || (names[0] == first) != (sweeps < 2) {
			t.Fatal(sweeps, first, names)
		}
		c.settle(t)
		c.sound(t)
	}
}

func TestSharedOrphanJustSentStays(t *testing.T) {
	t.Parallel()
	c := newComputers(t)
	data := noise(200 << 10)
	c.b.once(&c.b.after, "put", func(string) error {
		for i := range 10 {
			c.clean(t, i%2)
		}
		if names := c.b.names(t); len(names) != 1 {
			t.Error(names)
		}
		return nil
	})
	mustPut(t, c.d[0], "a.bin", 0, data)
	c.sound(t)
	// What nobody can place is not touched.
	for _, name := range []string{blockFolder + api.HashBlock(data), blockFolder + "x", "log/1"} {
		if err := c.b.Put(bg, name, data); err != nil {
			t.Fatal(err)
		}
	}
	before := len(c.b.names(t))
	c.settle(t)
	if after := len(c.b.names(t)); after != before {
		t.Fatal(before, after)
	}
}

// Every step fails once, before and after it took effect.
func TestSharedBlocksAfterFailures(t *testing.T) {
	t.Parallel()
	for _, call := range []string{"size", "put", "delete", "list", "get"} {
		for _, lostAnswer := range []bool{false, true} {
			t.Run(fmt.Sprint(call, lostAnswer), func(t *testing.T) {
				c := newComputers(t)
				hook := &c.b.before
				if lostAnswer {
					hook = &c.b.after
				}
				fail := func() {
					c.b.once(hook, call, func(string) error { return remote.ErrUnavailable })
				}
				data, waits := noise(200<<10), noise(200<<10)
				steps := func() {
					for i := range 2 {
						fail()
						resend(c.d[i], "a.bin", 0, data)
						fail()
						c.d[i].PutBlock(bg, api.HashBlock(data), data)
						c.d[i].PutBlock(bg, api.HashBlock(waits), waits)
					}
				}
				steps()
				for i := range 12 {
					fail()
					c.s[i%2].Clean(bg)
					c.add(8 * day)
				}
				steps()
				c.b.always(hook, nil)
				if _, err := resend(c.d[1], "b.bin", 0, data); err != nil {
					t.Fatal(err)
				}
				c.settle(t)
				c.sound(t)
				if names := c.b.names(t); len(names) != 1 {
					t.Fatal(names)
				}
			})
		}
	}
}

func TestSharedCleanUpGoesOnAfterACrash(t *testing.T) {
	t.Parallel()
	c := newComputers(t)
	send(t, c.d[0], noise(200<<10))
	c.add(uploadLife + day)
	c.clean(t, 0)
	c.add(droppedLife + day)
	// The object is gone but the note about it stays.
	c.b.once(&c.b.after, "delete", func(string) error { return errors.New("crash") })
	if _, err := c.s[0].Clean(bg); err == nil {
		t.Fatal("no crash")
	}
	left := func() (n int) {
		if err := c.s[1].read(bg, func(q *conn) error { _, err := q.get(`SELECT COUNT(*) FROM dropped`, nil, &n); return err }); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := left(); n != 1 {
		t.Fatal(n)
	}
	c.clean(t, 1)
	if n, names := left(), c.b.names(t); n != 0 || len(names) != 0 {
		t.Fatal(n, names)
	}
}

// Whatever the order, a file that was saved can always be read from the bucket.
func TestSharedBlocksInAnyOrder(t *testing.T) {
	t.Parallel()
	rounds := 60
	if testing.Short() {
		rounds = 15
	}
	for seed := range uint64(rounds) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			c := newComputers(t)
			r := rand.New(rand.NewPCG(seed, 1))
			var pool [4][]byte
			for i := range pool {
				pool[i] = noise(api.MaxInline + 1 + i)
			}
			step := func(i int) {
				d, data := c.d[i], pool[r.IntN(len(pool))]
				switch r.IntN(7) {
				case 0, 1:
					resend(d, fmt.Sprint("f", r.IntN(3)), 0, data)
				case 2:
					d.PutBlock(bg, api.HashBlock(data), data)
				case 3:
					d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: fmt.Sprint("g", r.IntN(100)), Content: &api.Content{Size: int64(len(data)), Blocks: []string{api.HashBlock(data)}}}}})
				case 4, 5:
					c.s[i].Clean(bg)
				case 6:
					c.add(time.Duration(r.IntN(40)) * day)
				}
			}
			var acting sync.Mutex // only one step of the other computer at a time
			hook := func(call, name string) error {
				if !acting.TryLock() {
					return nil
				}
				defer acting.Unlock()
				if r.IntN(3) > 0 {
					return nil
				}
				step(1)
				if r.IntN(8) == 0 {
					return remote.ErrUnavailable
				}
				return nil
			}
			c.b.always(&c.b.before, hook)
			c.b.always(&c.b.after, hook)
			for range 25 {
				step(0)
			}
			c.b.always(&c.b.before, nil)
			c.b.always(&c.b.after, nil)
			c.sound(t)
			c.settle(t)
			c.sound(t)
		})
	}
}

func TestSharedBlocksSideBySide(t *testing.T) {
	t.Parallel()
	c := newComputers(t)
	var pool [6][]byte
	for i := range pool {
		pool[i] = noise(api.MaxInline + 1 + i)
	}
	var wg sync.WaitGroup
	for w := range 6 {
		wg.Go(func() {
			for i := range 15 {
				path := fmt.Sprintf("%d/%d", w, i)
				if _, err := resend(c.d[w%2], path, 0, pool[(w+i)%len(pool)]); err != nil && api.CodeOf(err) != api.CodeMissing && api.CodeOf(err) != api.CodeUnavailable {
					t.Errorf("computer %d saving %s: %v", w%2, path, err)
				}
			}
		})
	}
	for w := range 2 {
		wg.Go(func() {
			for range 10 {
				c.add(5 * day)
				c.clean(t, w)
			}
		})
	}
	wg.Wait()
	c.sound(t)
	c.settle(t)
	c.sound(t)
	if names := c.b.names(t); len(names) != len(pool) {
		t.Fatal(names)
	}
}

func TestIdleComputersWriteNothing(t *testing.T) {
	t.Parallel()
	c := newComputers(t)
	mustPut(t, c.d[0], "a.bin", 0, noise(200<<10))
	send(t, c.d[1], noise(200<<10))
	c.add(keyLife)
	c.settle(t)
	c.meet(t)
	watch, err := c.s[0].db.Conn(bg)
	if err != nil {
		t.Fatal(err)
	}
	defer watch.Close()
	version := func() (n int64) {
		if err := watch.QueryRowContext(bg, `PRAGMA data_version`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := version()
	c.b.always(&c.b.before, func(call, name string) error {
		if call != "list" {
			t.Error(call, name)
		}
		return nil
	})
	for i := range 6 {
		c.add(8 * day)
		c.clean(t, i%2)
	}
	if after := version(); after != before {
		t.Error("an idle clean-up wrote to the database")
	}
}

func TestOneComputerCleans(t *testing.T) {
	t.Parallel()
	c := newComputers(t)
	turn := func(i int) bool {
		t.Helper()
		yes, err := c.s[i].shared().turn(bg)
		if err != nil {
			t.Fatal(err)
		}
		return yes
	}
	send(t, c.d[0], noise(200<<10))
	c.clean(t, 0)
	if !turn(0) || !turn(1) {
		t.Fatal("a clean-up that found nothing kept others from it")
	}
	c.add(uploadLife + day)
	c.clean(t, 0)
	c.meet(t)
	if turn(0) || turn(1) {
		t.Fatal("the other computer would clean as well")
	}
	c.add(-2 * day)
	if !turn(1) {
		t.Fatal("a wrong clock stopped the clean-up")
	}
	c.add(3 * day)
	if !turn(1) {
		t.Fatal("nobody cleans the next day")
	}
}

func TestSharedPurgeFreesOnAnyComputer(t *testing.T) {
	t.Parallel()
	c := newComputers(t)
	data := noise(200 << 10)
	e := mustPut(t, c.d[0], "a.bin", 0, data)
	info, err := c.d[0].Info(bg)
	if err != nil {
		t.Fatal(err)
	}
	id := info.ID
	if err := c.s[0].signedIn(t, c.secret).DeleteDrive(bg, id); err != nil {
		t.Fatal(err)
	}
	freed, later, err := c.s[1].Purge(bg, id)
	if err != nil || later || freed.Blocks != 1 {
		t.Fatal(freed, later, err)
	}
	c.meet(t)
	if _, err := apitest.ReadAll(bg, c.d[0], e.ID, 0); err == nil {
		t.Fatal("a purged file can be read")
	}
	c.settle(t)
	if names, cached := c.b.names(t), c.s[0].shared().cache.hashes(); len(names)+len(cached) != 0 {
		t.Fatal(names, cached)
	}
}

func TestSharedBlockIsRepaired(t *testing.T) {
	t.Parallel()
	c := newComputers(t)
	data := noise(200 << 10)
	hash := api.HashBlock(data)
	mustPut(t, c.d[0], "a.bin", 0, data)
	old := c.b.names(t)[0]
	if err := c.b.Memory.Delete(bg, old); err != nil {
		t.Fatal(err)
	}
	if got, err := c.s[0].Verify(bg, false); err != nil || len(got.Problems) != 1 {
		t.Fatalf("the cache hid that a block is gone: %+v %v", got, err)
	}
	c.meet(t)
	if err := c.d[1].PutBlock(bg, hash, data); err != nil {
		t.Fatal(err)
	}
	c.sound(t)
	// A block that is known to be lost is sent again as well.
	if err := c.s[0].write(bg, func(t *txn) error { return t.exec(`INSERT INTO lost (hash) VALUES (?)`, raw(hash)) }); err != nil {
		t.Fatal(err)
	}
	c.meet(t)
	mustPut(t, c.d[1], "b.bin", 0, data)
	c.meet(t)
	if lost, err := c.s[0].isLost(bg, hash); lost || err != nil {
		t.Fatal(lost, err)
	}
	c.settle(t)
	c.sound(t)
	if names := c.b.names(t); len(names) != 1 || names[0] == old {
		t.Fatal(names)
	}
}

func offline(string, string) error { return remote.ErrUnavailable }

func TestSharedBlocksAreReadOffline(t *testing.T) {
	t.Parallel()
	c := newComputers(t)
	read, unread := noise(5<<20), noise(200<<10)
	a := mustPut(t, c.d[0], "a.bin", 0, read)
	b := mustPut(t, c.d[0], "b.bin", 0, unread)
	c.meet(t)
	reads(t, c.d[1], a.ID, 0, read)
	c.b.always(&c.b.before, offline)
	reads(t, c.d[1], a.ID, 0, read)
	reads(t, c.d[0], b.ID, 0, unread) // it was saved here
	if _, err := apitest.ReadAll(bg, c.d[1], b.ID, 0); api.CodeOf(err) != api.CodeUnavailable || !strings.Contains(err.Error(), "The shared storage cannot be used now") {
		t.Fatal(err)
	}
	if err := c.d[1].PutBlock(bg, api.HashBlock(read[:70<<10]), read[:70<<10]); api.CodeOf(err) != api.CodeUnavailable {
		t.Fatal(err)
	}
	// Part of a block, and what is damaged on the way or in the cache.
	hash := api.HashBlock(unread)
	r, err := c.d[0].ReadBlock(bg, hash, 100, 50)
	if err != nil {
		t.Fatal(err)
	}
	if part, _ := io.ReadAll(r); string(part) != string(unread[100:150]) {
		t.Fatal("another part")
	}
	cache := c.s[0].shared().cache
	if err := os.WriteFile(cache.file(hash), unread[:1000], 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := apitest.ReadAll(bg, c.d[0], b.ID, 0); api.CodeOf(err) != api.CodeUnavailable {
		t.Fatal("a damaged file was used:", err)
	}
	c.b.always(&c.b.before, nil)
	reads(t, c.d[0], b.ID, 0, unread)
	cache.remove(hash)
	if err := c.b.Put(bg, c.name(t, hash), unread[1:]); err != nil {
		t.Fatal(err)
	}
	if _, err := apitest.ReadAll(bg, c.d[0], b.ID, 0); err == nil || cache.get(hash) != nil {
		t.Fatal("a damaged object was used")
	}
}

func (c *computers) name(t testing.TB, hash string) string {
	t.Helper()
	name, err := c.s[0].shared().name(bg, hash)
	if err != nil {
		t.Fatal(err)
	}
	return name
}

func TestSharedReadersShareADownload(t *testing.T) {
	t.Parallel()
	c := newComputers(t)
	data := noise(200 << 10)
	e := mustPut(t, c.d[0], "a.bin", 0, data)
	c.meet(t)
	var mu sync.Mutex
	gets, begun := 0, make(chan struct{})
	release := make(chan struct{})
	c.b.always(&c.b.before, func(call, _ string) error {
		if call == "get" {
			mu.Lock()
			gets++
			if gets == 1 {
				close(begun)
			}
			mu.Unlock()
			<-release
		}
		return nil
	})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { reads(t, c.d[1], e.ID, 0, data) })
	}
	<-begun
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if _, err := c.s[1].shared().load(ctx, api.HashBlock(data)); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	close(release)
	wg.Wait()
	if gets != 1 {
		t.Error(gets, "downloads")
	}
}

func TestBlockCacheHasLimits(t *testing.T) {
	t.Parallel()
	free := uint64(100 << 30)
	c := &blockCache{dir: filepath.Join(t.TempDir(), "cache [1]"), limit: 1000, space: func(string) (uint64, uint64, error) { return free, 200 << 30, nil }}
	c.put("aa", nil) // not open yet
	c.open()
	var data [5][]byte
	var hash [5]string
	for i := range data {
		data[i] = noise(300)
		hash[i] = api.HashBlock(data[i])
	}
	for i := range 3 {
		c.put(hash[i], data[i])
	}
	has := func(want ...int) {
		t.Helper()
		var got []int
		for i := range hash {
			if _, err := os.Stat(c.file(hash[i])); err == nil {
				got = append(got, i)
			}
		}
		if !slices.Equal(got, want) || len(c.hashes()) != len(want) || c.total != int64(300*len(want)) {
			t.Fatal(got, want, c.total)
		}
	}
	has(0, 1, 2)
	c.get(hash[0])
	c.put(hash[3], data[3])
	has(0, 2, 3)
	c.put(hash[4], noise(1001))
	c.put(hash[0], data[0])
	has(0)

	if runtime.GOOS != "windows" {
		for _, name := range []string{c.dir, filepath.Dir(c.file(hash[0])), c.file(hash[0])} {
			if info, err := os.Stat(name); err != nil || info.Mode().Perm()&0o077 != 0 {
				t.Error(name, info.Mode(), err)
			}
		}
	}
	// The order survives a restart, and what a crash left does not.
	c.put(hash[1], data[1])
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(c.file(hash[1]), old, old); err != nil {
		t.Fatal(err)
	}
	torn := filepath.Join(c.dir, "tmp", "block1")
	if err := os.WriteFile(torn, data[1], 0o600); err != nil {
		t.Fatal(err)
	}
	c = &blockCache{dir: c.dir, limit: 700, space: c.space}
	c.open()
	has(0, 1)
	c.put(hash[2], data[2])
	has(0, 2)
	if _, err := os.Stat(torn); err == nil {
		t.Error("a file that was cut short stays")
	}
	// Others need the disk.
	free = 1 << 30
	c.trim()
	has()
	c.put(hash[2], data[2])
	has()
}

func TestBackupOfSharedDataStandsAlone(t *testing.T) {
	t.Parallel()
	c := newComputers(t)
	big, small := noise(5<<20), []byte("small")
	mustPut(t, c.d[0], "big.bin", 0, big)
	mustPut(t, c.d[1], "small.txt", 0, small)
	send(t, c.d[0], noise(200<<10))
	c.add(uploadLife + day)
	// The upload is dropped after the database was copied.
	backup := filepath.Join(t.TempDir(), "backup")
	c.b.once(&c.b.before, "get", func(string) error { c.clean(t, 0); return nil })
	if done, err := c.s[1].Backup(bg, backup, false); err != nil || done.Blocks != 3 {
		t.Fatalf("%+v %v", done, err)
	}
	if done, err := c.s[0].Backup(bg, backup, true); err != nil || done.Copied != 0 {
		t.Fatalf("%+v %v", done, err)
	}
	check := func(dir string) {
		t.Helper()
		s, err := Open(dir, Options{Log: quiet()})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if _, ok := s.blobs.(*Disk); !ok {
			t.Fatalf("%T", s.blobs)
		}
		if got, err := s.Verify(bg, true); err != nil || len(got.Problems) > 0 {
			t.Fatalf("%+v %v", got, err)
		}
		d := openAs(t, s, c.secret, "Work")
		for path, want := range map[string][]byte{"big.bin": big, "small.txt": small} {
			e, err := d.Stat(bg, path)
			if err != nil {
				t.Fatal(err)
			}
			reads(t, d, e.ID, 0, want)
		}
		if _, err := s.Clean(bg); err != nil {
			t.Fatal(err)
		}
	}
	c.b.always(&c.b.before, offline)
	to := filepath.Join(t.TempDir(), "new")
	if lost, err := Restore(bg, backup, to, RestoreOptions{}); lost != 0 || err != nil {
		t.Fatal(lost, err)
	}
	check(to)
	check(backup)
}

func TestSharedDataWithoutItsStorage(t *testing.T) {
	t.Parallel()
	c := newComputers(t)
	mustPut(t, c.d[0], "a.bin", 0, noise(200<<10))
	s, err := Attach(c.s[0].dir, Options{Log: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	to := filepath.Join(t.TempDir(), "backup")
	if _, err := s.Backup(bg, to, false); err == nil || !strings.Contains(err.Error(), "several computers share") {
		t.Fatal(err)
	}
	if _, err := os.Stat(to); err == nil {
		t.Fatal("a refused backup left a folder")
	}
	if _, err := s.Verify(bg, false); err == nil {
		t.Fatal("verified without the bucket")
	}
	for _, s := range []*Store{s, c.s[1], c.s[0]} {
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Open(c.s[0].dir, Options{Log: quiet()}); err == nil || !strings.Contains(err.Error(), "shared") {
		t.Fatal(err)
	}
	if _, err := Restore(bg, c.s[0].dir, filepath.Join(t.TempDir(), "new"), RestoreOptions{}); err == nil || !strings.Contains(err.Error(), "admin backup") {
		t.Fatal(err)
	}
}
