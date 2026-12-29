// Package blocks caches content blocks on disk, named by their SHA-256.
package blocks

import (
	"cmp"
	"container/list"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// Fetch returns the bytes of a block from wherever it is kept.
type Fetch func(ctx context.Context, hash string) ([]byte, error)

const (
	fetchTimeout = 60 * time.Second
	// Readers wait for these, and can still ask alone.
	gatherTimeout = 5 * time.Second
	touchEvery    = time.Hour
	prefetchers   = 4
	prefetchRoom  = 64

	// Small blocks have their own memory, so that one big file read through
	// does not push out the thousands a search goes over.
	smallBlock = 256 << 10
	smallMem   = 48 << 20
	largeMem   = 32 << 20
	// A shorter read of a large block takes only its range from disk.
	streamRead = 64 << 10
)

var (
	errClosed = errors.New("blocks: cache is closed")
	errMissed = errors.New("blocks: not among many")
)

// Block names a block and its size.
type Block struct {
	Hash string
	Size int64
}

type entry struct {
	hash     string
	size     int64
	touched  time.Time
	verified bool
	at       int64 // in the pack, for a small one
}

type memBlock struct {
	hash string
	data []byte
}

type memory struct {
	max, used int
	order     list.List
	at        map[string]*list.Element
}

func (m *memory) get(hash string) ([]byte, bool) {
	e, ok := m.at[hash]
	if !ok {
		return nil, false
	}
	m.order.MoveToFront(e)
	return e.Value.(*memBlock).data, true
}

func (m *memory) put(hash string, data []byte) {
	if _, ok := m.at[hash]; ok || len(data) > m.max {
		return
	}
	m.at[hash] = m.order.PushFront(&memBlock{hash, data})
	m.used += len(data)
	for m.used > m.max {
		b := m.order.Remove(m.order.Back()).(*memBlock)
		delete(m.at, b.hash)
		m.used -= len(b.data)
	}
}

type flight struct {
	done chan struct{}
	data []byte
	err  error
}

type job struct {
	hash  string
	size  int64
	fetch Fetch
}

// Cache is safe for concurrent use.
type Cache struct {
	dir    string
	limit  int64
	ctx    context.Context
	cancel context.CancelFunc
	queue  chan job
	pack   *pack
	wg     sync.WaitGroup

	mu           sync.Mutex
	closed       bool
	used         int64
	order        list.List // of *entry, most recently used first
	disk         map[string]*list.Element
	small, large memory
	flights      map[string]*flight
}

// Open makes or takes over the cache in dir, holding at most limit bytes there.
func Open(dir string, limit int64) (*Cache, error) {
	c := &Cache{
		dir: dir, limit: limit, queue: make(chan job, prefetchRoom),
		disk:    map[string]*list.Element{},
		small:   memory{max: smallMem, at: map[string]*list.Element{}},
		large:   memory{max: largeMem, at: map[string]*list.Element{}},
		flights: map[string]*flight{},
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	// Whatever is in tmp was being written when a process died.
	if err := os.RemoveAll(c.tmp()); err != nil {
		return nil, err
	}
	if err := os.Mkdir(c.tmp(), 0o700); err != nil {
		return nil, err
	}
	var small []*entry
	var err error
	if c.pack, small, err = openPack(dir); err != nil {
		return nil, err
	}
	if err := c.scan(small); err != nil {
		c.pack.close()
		return nil, err
	}
	c.remove(c.shrink())
	c.ctx, c.cancel = context.WithCancel(context.Background())
	for range prefetchers {
		c.wg.Go(c.prefetch)
	}
	return c, nil
}

func (c *Cache) tmp() string { return filepath.Join(c.dir, "tmp") }

func (c *Cache) path(hash string) string { return filepath.Join(c.dir, hash[:2], hash) }

func (c *Cache) scan(found []*entry) error {
	var mu sync.Mutex
	var wg sync.WaitGroup
	var failed error
	gate := make(chan struct{}, 8)
	for i := range 256 {
		sub := fmt.Sprintf("%02x", i)
		gate <- struct{}{}
		wg.Go(func() {
			defer func() { <-gate }()
			files, err := os.ReadDir(filepath.Join(c.dir, sub))
			var part []*entry
			for _, file := range files {
				name := file.Name()
				if !api.ValidHash(name) || name[:2] != sub || !file.Type().IsRegular() {
					continue
				}
				if info, err := file.Info(); err == nil && info.Size() <= packed {
					os.Remove(c.path(name)) // cut short
				} else if err == nil {
					part = append(part, &entry{hash: name, size: info.Size(), touched: info.ModTime()})
				}
			}
			mu.Lock()
			defer mu.Unlock()
			found = append(found, part...)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				failed = err
			}
		})
	}
	wg.Wait()
	slices.SortFunc(found, func(a, b *entry) int { return cmp.Compare(b.touched.UnixNano(), a.touched.UnixNano()) })
	for _, e := range found {
		c.disk[e.hash] = c.order.PushBack(e)
		c.used += e.size
	}
	return failed
}

// shrink takes the least recently used entries out until the limit holds. The
// caller holds mu and removes the files afterwards.
func (c *Cache) shrink() []*entry {
	var out []*entry
	for c.used > c.limit && c.order.Len() > 0 {
		e := c.order.Remove(c.order.Back()).(*entry)
		delete(c.disk, e.hash)
		c.used -= e.size
		out = append(out, e)
	}
	return out
}

func (c *Cache) remove(victims []*entry) {
	for _, e := range victims {
		if e.size <= packed {
			c.pack.remove(e)
			continue
		}
		err := os.Remove(c.path(e.hash))
		if err == nil || errors.Is(err, fs.ErrNotExist) {
			continue
		}
		// Still there, so it still counts.
		c.mu.Lock()
		if _, ok := c.disk[e.hash]; !ok {
			c.disk[e.hash] = c.order.PushFront(e)
			c.used += e.size
		}
		c.mu.Unlock()
	}
}

// forget drops a block whose file is damaged or gone.
func (c *Cache) forget(hash string) {
	c.mu.Lock()
	var victims []*entry
	if at, ok := c.disk[hash]; ok {
		e := c.order.Remove(at).(*entry)
		delete(c.disk, hash)
		c.used -= e.size
		victims = []*entry{e}
	}
	c.mu.Unlock()
	c.remove(victims)
}

func (c *Cache) mem(size int) *memory {
	if size <= smallBlock {
		return &c.small
	}
	return &c.large
}

func (c *Cache) memGet(hash string) ([]byte, bool) {
	if data, ok := c.small.get(hash); ok {
		return data, true
	}
	return c.large.get(hash)
}

// use marks a block as read, and reports whether its file time is due. The
// caller holds mu.
func (c *Cache) use(hash string) (e *entry, due bool) {
	at, ok := c.disk[hash]
	if !ok {
		return nil, false
	}
	c.order.MoveToFront(at)
	e = at.Value.(*entry)
	if now := time.Now(); now.Sub(e.touched) > touchEvery {
		e.touched, due = now, true
	}
	return e, due
}

// ReadAt fills p from off of a block of the given size. Like io.ReaderAt it
// returns io.EOF when the block ends before p is full.
func (c *Cache) ReadAt(ctx context.Context, hash string, size int64, p []byte, off int64, fetch Fetch) (int, error) {
	if !api.ValidHash(hash) || size < 0 || size > api.BlockSize || off < 0 {
		return 0, fmt.Errorf("blocks: bad read of %q: size %d, offset %d", hash, size, off)
	}
	if off >= size {
		return 0, io.EOF
	}
	want := int(min(int64(len(p)), size-off))

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return 0, errClosed
	}
	data, hit := c.memGet(hash)
	e, due := c.use(hash)
	ranged := !hit && e != nil && e.verified && e.size == size && size > smallBlock && want < streamRead
	c.mu.Unlock()
	if due && size <= packed {
		c.pack.touch(hash, time.Now())
	} else if due {
		now := time.Now()
		os.Chtimes(c.path(hash), now, now)
	}
	if ranged {
		if c.readRange(hash, p[:want], off) {
			return finish(want, p)
		}
		c.forget(hash)
	}
	if !hit {
		var err error
		if data, err = c.load(ctx, hash, size, fetch); err != nil {
			return 0, err
		}
	}
	if int64(len(data)) != size {
		return 0, fmt.Errorf("blocks: %s has %d bytes, not %d", hash, len(data), size)
	}
	return finish(copy(p, data[off:]), p)
}

func finish(n int, p []byte) (int, error) {
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (c *Cache) readRange(hash string, p []byte, off int64) bool {
	f, err := os.Open(c.path(hash))
	if err != nil {
		return false
	}
	defer f.Close()
	n, _ := f.ReadAt(p, off)
	return n == len(p)
}

// load returns a whole block, joining whoever is already getting it.
func (c *Cache) load(ctx context.Context, hash string, size int64, fetch Fetch) ([]byte, error) {
	for {
		c.mu.Lock()
		if data, ok := c.memGet(hash); ok {
			c.mu.Unlock()
			return data, nil
		}
		fl := c.flights[hash]
		if fl == nil {
			if c.closed {
				c.mu.Unlock()
				return nil, errClosed
			}
			fl = &flight{done: make(chan struct{})}
			c.flights[hash] = fl
			c.wg.Go(func() { c.fly(fl, hash, size, fetch) })
		}
		c.mu.Unlock()
		select {
		case <-fl.done:
			if fl.err != errMissed {
				return fl.data, fl.err
			}
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// Gather gets many blocks at once in the background, and calls done after that.
// Who reads one of them meanwhile waits for it, and fetches it alone if fetch
// does not return it. It reports how many it asks for: those here and those on
// their way are left out.
func (c *Cache) Gather(want []Block, fetch func(ctx context.Context, hashes []string) ([][]byte, error), done func(error)) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return 0
	}
	var hashes []string
	var flights []*flight
	var sizes []int64
	for _, b := range want {
		_, here := c.memGet(b.Hash)
		if here || c.disk[b.Hash] != nil || c.flights[b.Hash] != nil || !api.ValidHash(b.Hash) {
			continue
		}
		fl := &flight{done: make(chan struct{}), err: errMissed}
		c.flights[b.Hash] = fl
		hashes, flights, sizes = append(hashes, b.Hash), append(flights, fl), append(sizes, b.Size)
	}
	if len(hashes) == 0 {
		return 0
	}
	c.wg.Go(func() {
		ctx, cancel := context.WithTimeout(c.ctx, gatherTimeout)
		got, err := fetch(ctx, hashes)
		cancel()
		got = got[:min(len(got), len(hashes))]
		for i, data := range got {
			if data != nil && int64(len(data)) == sizes[i] && api.HashBlock(data) == hashes[i] {
				flights[i].data, flights[i].err = data, nil
			}
		}
		c.mu.Lock()
		for i, fl := range flights {
			if fl.err == nil {
				c.mem(len(fl.data)).put(hashes[i], fl.data)
			}
			delete(c.flights, hashes[i])
			close(fl.done)
		}
		c.mu.Unlock()
		for i, fl := range flights {
			if fl.err == nil {
				c.write(hashes[i], fl.data)
			}
		}
		done(err)
	})
	return len(hashes)
}

func (c *Cache) fly(fl *flight, hash string, size int64, fetch Fetch) {
	defer func() {
		c.mu.Lock()
		delete(c.flights, hash)
		c.mu.Unlock()
		close(fl.done)
	}()
	if fl.data = c.fromDisk(hash, size); fl.data != nil {
		return
	}
	ctx, cancel := context.WithTimeout(c.ctx, fetchTimeout)
	defer cancel()
	data, err := fetch(ctx, hash)
	switch {
	case err != nil:
		fl.err = err
	case int64(len(data)) != size || api.HashBlock(data) != hash:
		fl.err = fmt.Errorf("blocks: fetch of %s returned other bytes (%d of them)", hash, len(data))
	default:
		fl.data = data
		c.keep(hash, data)
		c.write(hash, data) // A cache that cannot write still serves the read.
	}
}

func (c *Cache) keep(hash string, data []byte) {
	c.mu.Lock()
	c.mem(len(data)).put(hash, data)
	c.mu.Unlock()
}

func (c *Cache) fromDisk(hash string, size int64) []byte {
	c.mu.Lock()
	var e entry
	at, ok := c.disk[hash]
	if ok {
		e = *at.Value.(*entry)
	}
	c.mu.Unlock()
	if !ok {
		return nil
	}
	data := c.stored(&e, size)
	if data == nil || !e.verified && api.HashBlock(data) != hash {
		c.forget(hash)
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if at, ok := c.disk[hash]; ok {
		at.Value.(*entry).verified = true
	}
	c.mem(len(data)).put(hash, data)
	return data
}

// stored returns what is on disk if that has the size it should.
func (c *Cache) stored(e *entry, size int64) []byte {
	if e.size != size {
		return nil
	}
	if e.size <= packed {
		if data := c.pack.get(e); int64(len(data)) == size {
			return data
		}
		return nil
	}
	f, err := os.Open(c.path(e.hash))
	if err != nil {
		return nil
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || info.Size() != size {
		return nil
	}
	data := make([]byte, size)
	if _, err = io.ReadFull(f, data); err != nil {
		return nil
	}
	return data
}

// write puts a block on disk if it fits the limit.
func (c *Cache) write(hash string, data []byte) error {
	size := int64(len(data))
	c.mu.Lock()
	if _, ok := c.disk[hash]; ok || size > c.limit {
		c.mu.Unlock()
		return nil
	}
	c.used += size // Held for this block while it is written.
	victims := c.shrink()
	c.mu.Unlock()
	c.remove(victims)

	var at int64
	var err error
	if size <= packed {
		at = c.pack.put(hash, data)
	} else {
		err = c.writeFile(hash, data)
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.disk[hash]; ok || err != nil {
		c.used -= size
		return err
	}
	c.disk[hash] = c.order.PushFront(&entry{hash: hash, size: size, touched: time.Now(), verified: true, at: at})
	return nil
}

func (c *Cache) writeFile(hash string, data []byte) error {
	f, err := os.CreateTemp(c.tmp(), "block-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err := cmp.Or(err, f.Close()); err != nil {
		return err
	}
	if err := os.Mkdir(filepath.Dir(c.path(hash)), 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return os.Rename(f.Name(), c.path(hash))
}

// Put stores a block whose hash the caller vouches for.
func (c *Cache) Put(hash string, data []byte) error {
	if !api.ValidHash(hash) || len(data) > api.BlockSize {
		return fmt.Errorf("blocks: bad block %q of %d bytes", hash, len(data))
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return errClosed
	}
	c.wg.Add(1)
	c.mu.Unlock()
	defer c.wg.Done()
	data = slices.Clone(data)
	c.keep(hash, data)
	return c.write(hash, data)
}

// Prefetch gets a block in the background, or not at all when too many wait.
func (c *Cache) Prefetch(hash string, size int64, fetch Fetch) {
	if !api.ValidHash(hash) || size < 0 || size > api.BlockSize || c.ready(hash) {
		return
	}
	select {
	case c.queue <- job{hash, size, fetch}:
	default:
	}
}

func (c *Cache) prefetch() {
	for {
		select {
		case <-c.ctx.Done():
			return
		case j := <-c.queue:
			if !c.ready(j.hash) {
				c.load(c.ctx, j.hash, j.size, j.fetch) // The reader that needs it sees the error.
			}
		}
	}
}

// ready reports whether a block is in memory.
func (c *Cache) ready(hash string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.memGet(hash)
	return ok
}

// Has reports whether a block can be read without fetching it.
func (c *Cache) Has(hash string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.disk[hash]; ok {
		return true
	}
	_, ok := c.memGet(hash)
	return ok
}

// SetLimit changes how many bytes may be on disk.
func (c *Cache) SetLimit(limit int64) {
	c.mu.Lock()
	c.limit = limit
	victims := c.shrink()
	c.mu.Unlock()
	c.remove(victims)
}

// Used is the number of bytes on disk.
func (c *Cache) Used() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.used
}

// Close stops all fetching and waits for it to end.
func (c *Cache) Close() error {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	c.cancel()
	c.wg.Wait()
	return c.pack.close()
}
