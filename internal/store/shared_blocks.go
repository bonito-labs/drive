package store

import (
	"bytes"
	"container/list"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/remote"
)

// Several computers share one bucket, and nothing stops one of them between
// deciding to delete an object and doing it: it may sleep for a month there.
// So safety rests on names and on the order of the log, never on clocks:
//
//   - Every upload has a name that was never used, blocks/HASH.SWEEP.RANDOM, and
//     only the call that made it can record it, once, in named.
//   - A transaction that finds a block unused takes its name out of named. All
//     transactions have one order, so a commit either came before, and the block
//     is used, or finds no block and asks for it again. The name is then dead for
//     good, and deleting the object at any later time harms nobody.
//   - An upload that was never recorded is dead once the count in meta, sweep, is
//     two past the one in its name, since recording it is refused from then on.
//     A copy of the database with that count that lacks the name proves it.
//
// The times below only decide how long garbage stays.
const (
	blockFolder = "blocks/"
	sweepLife   = 7 * 24 * time.Hour // the least time between two sweeps
	// Snapshots of the database, backups that are running and computers that are
	// behind may still name a block that nothing uses any more.
	droppedLife = 30 * 24 * time.Hour
	sharedTries = 5
	cleanedLife = 20 * time.Hour // how long other computers leave the cleaning alone
	sharedClean = 6 * time.Hour  // how often each looks whether to clean
)

// sharedBlocks keeps blocks in the bucket of a shared database.
type sharedBlocks struct {
	s       *Store
	objects remote.Objects // nil if only what is here can be used
	cache   *blockCache    // may be nil
	own     *Disk          // what the folder had before it was shared; may be nil

	mu      sync.Mutex
	loading map[string]*loading
	pinned  map[string]*pin
	lane    lane
}

// pin is a block that a write brought here before its transaction.
type pin struct {
	data []byte
	n    int
}

type loading struct {
	done chan struct{}
	data []byte
	err  error

	later bool                    // nobody but the index waits for it
	stop  context.CancelCauseFunc // ends its request, if one is under way
}

func newSharedBlocks(s *Store, objects remote.Objects, cache *blockCache) *sharedBlocks {
	return &sharedBlocks{s: s, objects: objects, cache: cache, loading: map[string]*loading{}, pinned: map[string]*pin{}, lane: lane{changed: make(chan struct{})}}
}

// shared returns nil when the blocks are not in a shared bucket.
func (s *Store) shared() *sharedBlocks {
	b, _ := s.blobs.(*sharedBlocks)
	return b
}

// sharedBlobs returns nil when this data is not shared.
func (s *Store) sharedBlobs(attached bool) *sharedBlocks {
	if s.sh == nil {
		return nil
	}
	cache := &blockCache{dir: filepath.Join(s.dir, "cache"), limit: s.keptLimit()}
	if !attached {
		cache.open()
	}
	var objects remote.Objects
	if s.sh.log != nil {
		objects = s.sh.log.Objects()
	}
	b := newSharedBlocks(s, objects, cache)
	b.own = &Disk{dir: filepath.Join(s.dir, "blocks")}
	return b
}

func noStorage() error {
	return api.Errorf(api.CodeUnavailable, "The large files of this data are in storage that several computers share, and this command has no access to it.")
}

// direct reads the bucket itself.
func (b *sharedBlocks) direct() *sharedBlocks { return newSharedBlocks(b.s, b.objects, nil) }

// trouble keeps only what the store tells apart.
func trouble(ctx context.Context, err error) error {
	switch {
	case err == nil, errors.Is(err, fs.ErrNotExist):
		return err
	case ctx.Err() != nil:
		return ctx.Err()
	}
	return fmt.Errorf("%w: %v", errBucket, err)
}

func newBlockName(hash string, sweep int64) string {
	var b [16]byte
	rand.Read(b[:])
	return fmt.Sprintf("%s%s.%d.%x", blockFolder, hash, sweep, b)
}

func parseBlockName(name string) (hash string, sweep int64, ok bool) {
	rest, ok := strings.CutPrefix(name, blockFolder)
	parts := strings.Split(rest, ".")
	if !ok || len(parts) != 3 || !api.ValidHash(parts[0]) || len(parts[2]) != 32 {
		return "", 0, false
	}
	sweep, err := strconv.ParseInt(parts[1], 10, 64)
	return parts[0], sweep, err == nil && sweep >= 0
}

// placed is what the database says about where a block is.
type placed struct {
	name  string // "" if no object is recorded
	lost  bool
	sweep int64
}

func (p placed) good() bool { return p.name != "" && !p.lost }

func (q *conn) placed(hash string) (p placed, err error) {
	_, err = q.get(`SELECT COALESCE((SELECT o.name FROM named o JOIN blocks b ON b.n = o.block WHERE b.hash = ?1), ''),
		EXISTS (SELECT 1 FROM lost WHERE hash = ?1), COALESCE((SELECT value FROM meta WHERE key = 'sweep'), 0)`, []any{raw(hash)}, &p.name, &p.lost, &p.sweep)
	return p, err
}

// setName records the object of a block, instead of the one it had.
func (t *txn) setName(hash string, size int, name, old string, now time.Time) error {
	if err := t.exec(`INSERT INTO blocks (hash, size) VALUES (?, ?) ON CONFLICT DO NOTHING`, raw(hash), size); err != nil {
		return err
	}
	if old != "" {
		if err := t.exec(`INSERT INTO dropped (name, time) VALUES (?, ?)`, old, now.UnixNano()); err != nil {
			return err
		}
	}
	if err := t.exec(`INSERT INTO named (block, name) SELECT n, ? FROM blocks WHERE hash = ? ON CONFLICT (block) DO UPDATE SET name = excluded.name`, name, raw(hash)); err != nil {
		return err
	}
	return t.found(hash)
}

// keep stores a block unless it is there. The object bad does not count, whatever
// its size is. allowed may refuse the block before it is sent. record runs in the
// transaction that records it, and calls store there.
func (b *sharedBlocks) keep(ctx context.Context, hash string, data []byte, bad string, allowed func(q *conn, lost bool) error, record func(t *txn, lost bool, store func() error) error) error {
	s := b.s
	for range sharedTries {
		var was placed
		if err := s.read(ctx, func(q *conn) (err error) {
			if was, err = q.placed(hash); err != nil {
				return err
			}
			return allowed(q, was.lost)
		}); err != nil {
			return err
		}
		if b.objects == nil {
			return noStorage()
		}
		there := false
		if was.good() && was.name != bad {
			var err error
			if there, err = b.whole(ctx, was.name, int64(len(data))); err != nil {
				return s.fault(err)
			}
		}
		fresh := ""
		if !there {
			fresh = newBlockName(hash, was.sweep)
			if err := trouble(ctx, b.objects.Put(ctx, fresh, data)); err != nil {
				return s.fault(err) // a sweep finds what may have arrived
			}
		}
		// The database may have changed since, here or on another computer.
		var again, spare bool
		if err := s.write(ctx, func(t *txn) error {
			again, spare = false, false
			now, err := t.placed(hash)
			if err != nil {
				return err
			}
			switch {
			case fresh == "":
				again = !now.good()
			case now.good() && now.name != was.name:
				spare = true // another computer was first
			case now.sweep > was.sweep+1:
				again = true
			}
			if again {
				return nil
			}
			return record(t, now.lost, func() error {
				if fresh == "" || spare {
					return nil
				}
				return t.setName(hash, len(data), fresh, now.name, s.now())
			})
		}); err != nil {
			return err // whether it was recorded may be unknown, so leave the object
		}
		if fresh != "" && (spare || again) {
			b.objects.Delete(ctx, fresh) // or a sweep does
		}
		if !again {
			b.cache.put(hash, data)
			return nil
		}
	}
	return api.Errorf(api.CodeUnavailable, "Other computers keep changing the shared storage. Try again in a moment.")
}

func (b *sharedBlocks) whole(ctx context.Context, name string, size int64) (bool, error) {
	if b.objects == nil {
		return false, noStorage()
	}
	got, err := b.objects.Size(ctx, name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil && got == size, trouble(ctx, err)
}

// name finds the object of a block. It must not wait for a reader of the
// store, since the caller may hold one.
func (b *sharedBlocks) name(ctx context.Context, hash string) (string, error) {
	var name string
	db := b.s.db
	if v := b.s.viewing(); v != nil {
		defer v.leave()
		db = v.db
	}
	err := db.QueryRowContext(ctx, `SELECT o.name FROM named o JOIN blocks b ON b.n = o.block WHERE b.hash = ?`, raw(hash)).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("block %s has no object: %w", hash, fs.ErrNotExist)
	}
	return name, err
}

func (b *sharedBlocks) Put(context.Context, string, []byte) error {
	return errors.New("a shared block can only be stored together with its record")
}

func (b *sharedBlocks) Delete(context.Context, string) error {
	return errors.New("a shared block can only be deleted after its record")
}

func (b *sharedBlocks) Has(ctx context.Context, hash string, size int64) (bool, error) {
	name, err := b.name(ctx, hash)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return b.whole(ctx, name, size)
}

// Get reads the whole block, to check it and to keep it for the next time.
func (b *sharedBlocks) Get(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error) {
	data, err := b.load(ctx, hash)
	if err != nil {
		return nil, err
	}
	data = data[min(max(offset, 0), int64(len(data))):]
	return io.NopCloser(bytes.NewReader(data[:min(max(length, 0), int64(len(data)))])), nil
}

// here returns a block that can be had without the network, or nil.
func (b *sharedBlocks) here(hash string) []byte {
	b.mu.Lock()
	p := b.pinned[hash]
	b.mu.Unlock()
	if p != nil {
		return p.data
	}
	if data := b.cache.get(hash); data != nil {
		return data
	}
	if b.own != nil {
		if data, err := os.ReadFile(b.own.file(hash)); err == nil && api.HashBlock(data) == hash {
			return data
		}
	}
	return nil
}

// needBlocks leaves the transaction to bring these blocks here outside it.
type needBlocks []string

func (needBlocks) Error() string { return "this change has to read large files first" }

// near keeps a transaction from waiting for the network.
func (s *Store) near(q *conn, hashes ...string) error {
	b := s.shared()
	if b == nil {
		return nil
	}
	var need needBlocks
	for _, hash := range hashes {
		var one int
		if small, err := q.get(`SELECT 1 FROM small WHERE block = (SELECT n FROM blocks WHERE hash = ?)`, []any{raw(hash)}, &one); err != nil {
			return err
		} else if !small && b.here(hash) == nil {
			need = append(need, hash)
		}
	}
	if need != nil {
		return need
	}
	return nil
}

// bringing runs a write, again whenever its transaction needed large blocks.
func (b *sharedBlocks) bringing(ctx context.Context, write func() error) error {
	var mine []string
	defer func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		for _, hash := range mine {
			if p := b.pinned[hash]; p.n > 1 {
				p.n--
			} else {
				delete(b.pinned, hash)
			}
		}
	}()
	for range 20 {
		err := write()
		var need needBlocks
		if !errors.As(err, &need) {
			return err
		}
		for _, hash := range need {
			data, err := b.load(ctx, hash)
			if err != nil {
				return b.s.fault(err)
			}
			b.mu.Lock()
			if b.pinned[hash] == nil {
				b.pinned[hash] = &pin{data: data}
			}
			b.pinned[hash].n++
			b.mu.Unlock()
			mine = append(mine, hash)
		}
	}
	return api.Errorf(api.CodeUnavailable, "The files in this change keep changing. Try again in a moment.")
}

func (b *sharedBlocks) load(ctx context.Context, hash string) ([]byte, error) {
	for {
		if data := b.here(hash); data != nil {
			return data, nil
		}
		b.mu.Lock()
		l := b.loading[hash]
		later := ctx.Value(givesWay{}) != nil
		if l == nil {
			l = &loading{done: make(chan struct{}), later: later}
			b.loading[hash] = l
			b.enter(l)
			b.mu.Unlock()
			if l.data, l.err = b.fetch(ctx, hash, l); l.err == nil {
				b.cache.put(hash, l.data)
			}
			b.mu.Lock()
			delete(b.loading, hash)
			b.leave(l)
			b.mu.Unlock()
			close(l.done)
			return l.data, l.err
		}
		if l.later && !later {
			l.later = false
			b.enter(l)
		}
		b.mu.Unlock()
		select {
		case <-l.done:
			if l.err == nil {
				return l.data, nil
			}
			// It may only have been the other caller who gave up.
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (b *sharedBlocks) fetch(ctx context.Context, hash string, l *loading) ([]byte, error) {
	for last := ""; ; {
		name, err := b.name(ctx, hash)
		if err != nil {
			return nil, err
		}
		data, err := b.download(ctx, name, hash, l)
		if !errors.Is(err, fs.ErrNotExist) || name == last {
			return data, err
		}
		last = name // someone may just have replaced it
	}
}

// at reads an object and checks that it is this block.
func (b *sharedBlocks) at(ctx context.Context, name, hash string) ([]byte, error) {
	return b.download(ctx, name, hash, &loading{})
}

func (b *sharedBlocks) download(ctx context.Context, name, hash string, l *loading) ([]byte, error) {
	if b.objects == nil {
		return nil, noStorage()
	}
	for range 2 {
		var data []byte
		for {
			request, err := b.allowed(ctx, l)
			if err != nil {
				return nil, err
			}
			had, began := len(data), time.Now()
			data, err = b.rest(request, name, data)
			b.ended(len(data)-had, time.Since(began), err == nil)
			gaveWay := context.Cause(request) == errGaveWay
			l.stop(nil)
			if err == nil {
				break
			} else if !gaveWay {
				return nil, trouble(ctx, err)
			} else if api.HashBlock(data) == hash {
				break
			}
		}
		if api.HashBlock(data) == hash {
			return data, nil
		}
	}
	return nil, fmt.Errorf("block %s is damaged", hash)
}

// rest appends what follows data in an object, and returns what came with an error too.
func (b *sharedBlocks) rest(ctx context.Context, name string, data []byte) ([]byte, error) {
	r, err := b.objects.Get(ctx, name, int64(len(data)), -1)
	if err != nil {
		return data, err
	}
	more, err := io.ReadAll(io.LimitReader(r, int64(api.BlockSize+1-len(data))))
	return append(data, more...), errors.Join(err, r.Close())
}

// objectsIn calls fn for some of the objects of blocks at a time.
func (b *sharedBlocks) objectsIn(ctx context.Context, fn func([]remote.Object) error) error {
	if b.objects == nil {
		return noStorage()
	}
	var some []remote.Object
	var failed error
	flush := func() error {
		failed = errors.Join(fn(some), ctx.Err())
		some = some[:0]
		return failed
	}
	if err := b.objects.List(ctx, blockFolder, "", func(o remote.Object) error {
		if _, _, ok := parseBlockName(o.Name); !ok {
			return nil // not ours, or from a later version
		}
		if some = append(some, o); len(some) < cleanBatch {
			return nil
		}
		return flush()
	}); failed != nil {
		return failed
	} else if err != nil {
		return trouble(ctx, err)
	}
	return flush()
}

// List leaves out the objects that no block has.
func (b *sharedBlocks) List(ctx context.Context, fn func(hash string, size int64) error) error {
	return b.recorded(ctx, func(hash string, o remote.Object) error { return fn(hash, o.Size) })
}

// recorded calls fn for the object of each block.
func (b *sharedBlocks) recorded(ctx context.Context, fn func(hash string, o remote.Object) error) error {
	return b.objectsIn(ctx, func(some []remote.Object) error {
		var one int
		var found []remote.Object
		if err := b.s.read(ctx, func(q *conn) error {
			found = found[:0]
			for _, o := range some {
				if ok, err := q.get(`SELECT 1 FROM named WHERE name = ?`, []any{o.Name}, &one); err != nil {
					return err
				} else if ok {
					found = append(found, o)
				}
			}
			return nil
		}); err != nil {
			return err
		}
		for _, o := range found {
			hash, _, _ := parseBlockName(o.Name)
			if err := fn(hash, o); err != nil {
				return err
			}
		}
		return nil
	})
}

// objectsOf finds the objects of some blocks. One that is known to be lost has none.
func (b *sharedBlocks) objectsOf(ctx context.Context, sizes map[string]int64) (map[string]remote.Object, error) {
	found := map[string]remote.Object{}
	err := b.recorded(ctx, func(hash string, o remote.Object) error {
		if _, ok := sizes[hash]; !ok {
			return nil
		}
		lost, err := b.s.isLost(ctx, hash)
		if !lost {
			found[hash] = o
		}
		return err
	})
	return found, err
}

// mend sends again what is still on this computer and gone from the storage.
func (b *sharedBlocks) mend(ctx context.Context) error {
	here := map[string]int64{}
	b.cache.mu.Lock()
	for hash, e := range b.cache.files {
		here[hash] = e.Value.(cachedBlock).size
	}
	b.cache.mu.Unlock()
	if b.own != nil {
		if err := b.own.List(ctx, func(hash string, size int64) error { here[hash] = size; return nil }); err != nil {
			return err
		}
	}
	if len(here) == 0 || b.objects == nil {
		return nil
	}
	there, err := b.objectsOf(ctx, here)
	if err != nil {
		return err
	}
	for hash, size := range here {
		if o, ok := there[hash]; ok && o.Size == size {
			continue
		}
		if err := b.sendAgain(ctx, hash, ""); err != nil {
			return err
		}
	}
	return nil
}

// sendAgain stores a block that is on this computer under a new name, if the data
// still has it. bad is the object that turned out to be something else, or "".
func (b *sharedBlocks) sendAgain(ctx context.Context, hash, bad string) error {
	if known, err := b.s.knows(ctx, hash); err != nil || !known {
		return err
	}
	data := b.here(hash)
	if data == nil {
		return nil
	}
	return b.keep(ctx, hash, data, bad, func(*conn, bool) error { return nil }, func(t *txn, _ bool, store func() error) error {
		if known, err := t.has(hash); err != nil || !known {
			return err
		}
		return store()
	})
}

// drop takes the records of unused blocks away. Their objects go later.
func (b *sharedBlocks) drop(ctx context.Context, blocks []block, total *Cleaned) error {
	s := b.s
	for some := range slices.Chunk(blocks, cleanBatch) {
		var gone Cleaned
		if err := s.write(ctx, func(t *txn) error {
			gone = Cleaned{}
			for _, k := range some {
				n, err := t.run(`DELETE FROM blocks AS b WHERE n = ? AND `+unused, k.n)
				if err != nil {
					return err
				} else if n == 0 {
					continue
				}
				if err := t.exec(`INSERT INTO dropped (name, time) SELECT name, ? FROM named WHERE block = ?`, s.now().UnixNano(), k.n); err != nil {
					return err
				}
				if err := t.exec(`DELETE FROM named WHERE block = ?`, k.n); err != nil {
					return err
				}
				if err := t.found(k.hash); err != nil {
					return err
				}
				gone.Blocks++
				gone.Bytes += k.size
			}
			return s.cleaned(t, int64(gone.Blocks))
		}); err != nil {
			return err
		}
		total.Blocks += gone.Blocks
		total.Bytes += gone.Bytes
	}
	return nil
}

// sweep deletes the objects that nothing can use any more.
func (b *sharedBlocks) sweep(ctx context.Context, now time.Time, total *Cleaned) error {
	if b.objects == nil {
		return noStorage()
	}
	if err := b.deleteDropped(ctx, now); err != nil {
		return err
	}
	s := b.s
	var sweep int64
	young := false
	if err := b.objectsIn(ctx, func(some []remote.Object) error {
		var strays []remote.Object
		if err := s.read(ctx, func(q *conn) error {
			strays = strays[:0]
			// The count and the names must be from one moment.
			if _, err := q.get(`SELECT COALESCE((SELECT value FROM meta WHERE key = 'sweep'), 0)`, nil, &sweep); err != nil {
				return err
			}
			for _, o := range some {
				var known bool
				if _, err := q.get(`SELECT EXISTS (SELECT 1 FROM named WHERE name = ?1) OR EXISTS (SELECT 1 FROM dropped WHERE name = ?1)`, []any{o.Name}, &known); err != nil {
					return err
				} else if !known {
					strays = append(strays, o)
				}
			}
			return nil
		}); err != nil {
			return err
		}
		for _, o := range strays {
			_, made, _ := parseBlockName(o.Name)
			if made > sweep-2 {
				young = young || made <= sweep // else this copy is behind
				continue
			}
			if err := trouble(ctx, b.objects.Delete(ctx, o.Name)); err != nil {
				return err
			}
			total.Blocks++
			total.Bytes += o.Size
		}
		return nil
	}); err != nil || !young {
		return err
	}
	return s.write(ctx, func(t *txn) error {
		var now, last int64
		if _, err := t.get(`SELECT COALESCE((SELECT value FROM meta WHERE key = 'sweep'), 0), COALESCE((SELECT value FROM meta WHERE key = 'swept'), 0)`, nil, &now, &last); err != nil {
			return err
		}
		if now != sweep || lately(s.now(), last, sweepLife) {
			return nil
		}
		if err := t.exec(`INSERT INTO meta (key, value) VALUES ('sweep', ?), ('swept', ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, now+1, s.now().UnixNano()); err != nil {
			return err
		}
		return s.cleaned(t, 1)
	})
}

// lately says no to a time in the future, which came from a wrong clock.
func lately(now time.Time, then int64, life time.Duration) bool {
	age := now.Sub(time.Unix(0, then))
	return age >= 0 && age < life
}

func (b *sharedBlocks) deleteDropped(ctx context.Context, now time.Time) error {
	s := b.s
	before := now.Add(-droppedLife).UnixNano()
	for {
		var names []string
		if err := s.read(ctx, func(q *conn) error {
			names = names[:0]
			return q.each(`SELECT name FROM dropped d WHERE time < ? AND NOT EXISTS (SELECT 1 FROM named o WHERE o.name = d.name) LIMIT ?`, []any{before, cleanBatch}, func(rows *sql.Rows) (bool, error) {
				var name string
				err := rows.Scan(&name)
				names = append(names, name)
				return true, err
			})
		}); err != nil || len(names) == 0 {
			return err
		}
		group, inner := errgroup.WithContext(ctx)
		group.SetLimit(8)
		for _, name := range names {
			group.Go(func() error { return trouble(inner, b.objects.Delete(inner, name)) })
		}
		if err := group.Wait(); err != nil {
			return err
		}
		if err := s.write(ctx, func(t *txn) error {
			var gone int64
			for _, name := range names {
				n, err := t.run(`DELETE FROM dropped WHERE name = ?`, name)
				if err != nil {
					return err
				}
				gone += n
			}
			return s.cleaned(t, gone)
		}); err != nil {
			return err
		}
	}
}

// cleaned notes, in a transaction that removed n things, that the other
// computers need not clean today. One that removed nothing stays empty.
func (s *Store) cleaned(t *txn, n int64) error {
	if n == 0 || s.shared() == nil {
		return nil
	}
	return t.exec(`INSERT INTO meta (key, value) VALUES ('cleaned', ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, s.now().UnixNano())
}

// turn reports whether no computer has cleaned up lately.
func (b *sharedBlocks) turn(ctx context.Context) (bool, error) {
	var last int64
	err := b.s.read(ctx, func(q *conn) error {
		_, err := q.get(`SELECT value FROM meta WHERE key = 'cleaned'`, nil, &last)
		return err
	})
	return err == nil && !lately(b.s.now(), last, cleanedLife), err
}

// forget removes from this computer what the database has no more.
func (b *sharedBlocks) forget(ctx context.Context) error {
	for some := range slices.Chunk(b.cache.hashes(), cleanBatch) {
		var gone []string
		if err := b.s.read(ctx, func(q *conn) error {
			gone = gone[:0]
			for _, hash := range some {
				if known, err := q.has(hash); err != nil {
					return err
				} else if !known {
					gone = append(gone, hash)
				}
			}
			return nil
		}); err != nil {
			return err
		}
		for _, hash := range gone {
			b.cache.remove(hash)
		}
	}
	if b.own == nil {
		return nil
	}
	return b.own.List(ctx, func(hash string, _ int64) error {
		if known, err := b.s.knows(ctx, hash); err != nil || known {
			return err
		}
		if _, err := b.own.remove(ctx, hash); err != nil && !sharingViolation(err) {
			return err
		}
		return nil
	})
}

// namesIn reads where the blocks of a copy of the database are.
func namesIn(ctx context.Context, file string) (map[string]string, error) {
	names := map[string]string{}
	err := onDatabase(ctx, databaseURL(file), func(q *conn) error {
		return q.each(`SELECT b.hash, o.name FROM named o JOIN blocks b ON b.n = o.block`, nil, func(rows *sql.Rows) (bool, error) {
			var hash []byte
			var name string
			err := rows.Scan(&hash, &name)
			names[hex.EncodeToString(hash)] = name
			return true, err
		})
	})
	return names, err
}

const cacheLimit = 10 << 30

// blockCache keeps blocks that were read lately, so that they can be read again
// without the network. All of it can go at any time: a file counts only when
// its content has the right hash, so none of them is ever synced. Before open it
// only reads, and a nil one is empty.
type blockCache struct {
	dir   string
	limit int64
	space func(dir string) (free, size uint64, err error)

	mu    sync.Mutex
	files map[string]*list.Element // of cachedBlock; nil until open
	order *list.List               // the last used first
	total int64
}

type cachedBlock struct {
	hash string
	size int64
	used time.Time
}

func (c *blockCache) file(hash string) string { return filepath.Join(c.dir, hash[:2], hash) }

// open takes over the folder. If that fails the cache stays as it is.
func (c *blockCache) open() {
	tmp := filepath.Join(c.dir, "tmp")
	os.RemoveAll(tmp)
	if os.MkdirAll(tmp, 0o700) != nil {
		return
	}
	if c.space == nil {
		c.space = diskSpace
	}
	if c.limit == 0 {
		c.limit = cacheLimit
		if _, size, err := c.space(c.dir); err == nil {
			c.limit = min(c.limit, int64(size/10))
		}
	}
	var found []cachedBlock
	filepath.WalkDir(c.dir, func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !api.ValidHash(d.Name()) || name != c.file(d.Name()) {
			return nil
		}
		if info, err := d.Info(); err == nil {
			found = append(found, cachedBlock{d.Name(), info.Size(), info.ModTime()})
		}
		return nil
	})
	slices.SortFunc(found, func(a, b cachedBlock) int { return b.used.Compare(a.used) })
	c.mu.Lock()
	defer c.mu.Unlock()
	c.files, c.order, c.total = map[string]*list.Element{}, list.New(), 0
	for _, k := range found {
		c.files[k.hash] = c.order.PushBack(k)
		c.total += k.size
	}
	c.makeRoom(0)
}

func (c *blockCache) get(hash string) []byte {
	if c == nil {
		return nil
	}
	data, err := os.ReadFile(c.file(hash))
	if err != nil {
		return nil
	}
	if api.HashBlock(data) != hash {
		c.remove(hash)
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.files[hash]; e != nil {
		c.order.MoveToFront(e)
		// A restart needs the order only roughly.
		if k := e.Value.(cachedBlock); time.Since(k.used) > time.Minute {
			k.used = time.Now()
			e.Value = k
			os.Chtimes(c.file(hash), k.used, k.used)
		}
	}
	return data
}

func (c *blockCache) put(hash string, data []byte) {
	if c == nil {
		return
	}
	size := int64(len(data))
	c.mu.Lock()
	ok := c.files != nil && c.files[hash] == nil && c.makeRoom(size)
	c.mu.Unlock()
	if !ok {
		return
	}
	f, err := os.CreateTemp(filepath.Join(c.dir, "tmp"), "block")
	if err != nil {
		return
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if errors.Join(err, f.Close()) != nil || os.MkdirAll(filepath.Dir(c.file(hash)), 0o700) != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.files[hash] == nil && os.Rename(f.Name(), c.file(hash)) == nil {
		c.files[hash] = c.order.PushFront(cachedBlock{hash, size, time.Now()})
		c.total += size
	}
}

// makeRoom removes what was not used for longest until size more bytes fit and
// the disk keeps more room than new content and the reserve need.
func (c *blockCache) makeRoom(size int64) bool {
	free, disk, err := c.space(c.dir)
	if err != nil {
		return false
	}
	floor := int64(2*lowSpace(disk) + reserveFiles*reserveStep)
	over := max(c.total+size-c.limit, floor+size-int64(free))
	for tries := c.order.Len(); over > 0 && tries > 0; tries-- {
		e := c.order.Back()
		if size := e.Value.(cachedBlock).size; c.drop(e) {
			over -= size
		} else {
			c.order.MoveToFront(e)
		}
	}
	return over <= 0
}

func (c *blockCache) drop(e *list.Element) bool {
	k := e.Value.(cachedBlock)
	if err := os.Remove(c.file(k.hash)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false // Windows cannot remove an open file
	}
	c.order.Remove(e)
	delete(c.files, k.hash)
	c.total -= k.size
	return true
}

func (c *blockCache) remove(hash string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.files[hash]; e != nil {
		c.drop(e)
	}
}

// trim gives room back when the disk fills up.
func (c *blockCache) trim() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.files != nil {
		c.makeRoom(0)
	}
}

func (c *blockCache) hashes() []string {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	all := make([]string, 0, len(c.files))
	for hash := range c.files {
		all = append(all, hash)
	}
	return all
}
