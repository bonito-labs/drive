package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/merge"
)

// Blobs keeps blocks larger than api.MaxInline by hash. Smaller ones live in
// the database, where many of them cost one fsync.
type Blobs interface {
	// Put returns once the block would survive a power cut, at the latest after
	// the next commit to the database. Putting one that is there is fine.
	Put(ctx context.Context, hash string, data []byte) error
	Has(ctx context.Context, hash string, size int64) (bool, error)
	Get(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error)
	// Delete removes a block. One that is not there is fine.
	Delete(ctx context.Context, hash string) error
	// List calls fn for every block in any order.
	List(ctx context.Context, fn func(hash string, size int64) error) error
}

// Disk keeps blocks as files.
type Disk struct {
	dir string
	// early leaves the last part of making a block durable to the database
	// commit that records it. Until then a file may be there without its content.
	early bool
	// next is the bucket that the blocks are moving to. New ones go there at once.
	next atomic.Pointer[Bucket]
	// On Windows, opening a file during removal can return access denied or
	// a sharing violation instead of not found. Keep just the local system
	// calls apart so a reader can see the move and follow it to the bucket.
	files sync.RWMutex
}

// NewDisk uses a folder for blocks, making it when needed.
func NewDisk(dir string) (*Disk, error) {
	if err := os.MkdirAll(filepath.Join(dir, "tmp"), 0o700); err != nil {
		return nil, err
	}
	return &Disk{dir: dir}, syncDir(dir)
}

// sweep removes what writes that were cut short left. Nobody else may be writing.
func (d *Disk) sweep() {
	// A data folder can contain brackets. Treat its name literally.
	dir := filepath.Join(d.dir, "tmp")
	left, _ := os.ReadDir(dir)
	for _, entry := range left {
		os.Remove(filepath.Join(dir, entry.Name()))
	}
}

func (d *Disk) file(hash string) string { return filepath.Join(d.dir, hash[:2], hash) }

func (d *Disk) stat(hash string) (os.FileInfo, error) {
	if runtime.GOOS == "windows" {
		d.files.RLock()
		defer d.files.RUnlock()
	}
	return os.Stat(d.file(hash))
}

func (d *Disk) open(hash string) (*os.File, error) {
	if runtime.GOOS == "windows" {
		d.files.RLock()
		defer d.files.RUnlock()
	}
	return os.Open(d.file(hash))
}

func (d *Disk) unlink(hash string) error {
	if runtime.GOOS == "windows" {
		d.files.Lock()
		defer d.files.Unlock()
	}
	return os.Remove(d.file(hash))
}

func (d *Disk) Put(ctx context.Context, hash string, data []byte) error {
	if b := d.next.Load(); b != nil {
		if _, err := d.stat(hash); errors.Is(err, fs.ErrNotExist) {
			return b.Put(ctx, hash, data)
		}
		// Reading looks here first, and what is here may be no good.
		if err := b.putProven(ctx, hash, data); err != nil {
			return err
		}
		if err := d.unlink(hash); err != nil && !errors.Is(err, fs.ErrNotExist) && !sharingViolation(err) {
			return err
		}
		return nil
	}
	if there, err := d.Has(ctx, hash, int64(len(data))); err != nil || there && !d.early {
		return err
	}
	return d.replace(hash, data)
}

// replace also repairs a damaged block that still has the right size.
func (d *Disk) replace(hash string, data []byte) error {
	name := d.file(hash)
	f, err := os.CreateTemp(filepath.Join(d.dir, "tmp"), "block")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = d.sync(f)
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	err = os.Rename(f.Name(), name)
	if errors.Is(err, fs.ErrNotExist) { // the first block in its folder
		if err = os.MkdirAll(filepath.Dir(name), 0o700); err == nil {
			err = d.syncFolder(d.dir)
		}
		if err == nil {
			err = os.Rename(f.Name(), name)
		}
	}
	if err != nil {
		return err
	}
	return d.syncFolder(filepath.Dir(name))
}

func (d *Disk) syncFolder(dir string) error {
	if !d.early || runtime.GOOS == "windows" {
		return syncDir(dir)
	}
	folder, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.sync(folder), folder.Close())
}

func (d *Disk) sync(f *os.File) error {
	if d.early {
		return syncEarly(f)
	}
	return flush(f)
}

func (d *Disk) Has(ctx context.Context, hash string, size int64) (bool, error) {
	info, err := d.stat(hash)
	if errors.Is(err, fs.ErrNotExist) {
		if b := d.next.Load(); b != nil {
			return b.Has(ctx, hash, size)
		}
		return false, nil
	}
	return err == nil && info.Size() == size, err
}

func (d *Disk) Get(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error) {
	f, err := d.open(hash)
	if errors.Is(err, fs.ErrNotExist) {
		if b := d.next.Load(); b != nil {
			return b.Get(ctx, hash, offset, length)
		}
	}
	if err != nil {
		return nil, err
	}
	return struct {
		io.Reader
		io.Closer
	}{io.NewSectionReader(f, offset, length), f}, nil
}

func (d *Disk) Delete(ctx context.Context, hash string) error {
	_, err := d.remove(ctx, hash)
	return err
}

func (d *Disk) remove(ctx context.Context, hash string) (bool, error) {
	err := d.unlink(hash)
	if b := d.next.Load(); b != nil && (err == nil || errors.Is(err, fs.ErrNotExist)) {
		err = b.Delete(ctx, hash)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (d *Disk) List(ctx context.Context, fn func(hash string, size int64) error) error {
	// The disk comes first: a block that moves meanwhile is in one or both.
	if err := d.listFiles(ctx, fn); err != nil {
		return err
	}
	if b := d.next.Load(); b != nil {
		return b.List(ctx, fn)
	}
	return nil
}

func (d *Disk) listFiles(ctx context.Context, fn func(hash string, size int64) error) error {
	for i := range 256 {
		files, err := os.ReadDir(filepath.Join(d.dir, fmt.Sprintf("%02x", i)))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		for _, f := range files {
			info, err := f.Info()
			if errors.Is(err, fs.ErrNotExist) || err == nil && !api.ValidHash(f.Name()) {
				continue
			}
			if err == nil {
				err = fn(f.Name(), info.Size())
			}
			if err := errors.Join(err, ctx.Err()); err != nil {
				return err
			}
		}
	}
	return nil
}

// stripe is held while a block is written or deleted, so that cleaning up never
// removes one that was just sent again. It says nothing about other computers,
// for which sharedBlocks has names that are never used twice.
func (s *Store) stripe(hash string) func() {
	i, _ := strconv.ParseUint(hash[:2], 16, 8)
	s.stripes[i].Lock()
	return s.stripes[i].Unlock
}

func keepSmall(t *txn, hash string, data []byte) error {
	if err := t.exec(`INSERT INTO blocks (hash, size) VALUES (?, ?) ON CONFLICT DO NOTHING`, raw(hash), len(data)); err != nil {
		return err
	}
	if err := t.exec(`INSERT INTO small (block, data) SELECT n, ? FROM blocks WHERE hash = ? ON CONFLICT DO NOTHING`, data, raw(hash)); err != nil {
		return err
	}
	return t.found(hash)
}

// keep stores a block and remembers who sent it, which keeps it until a commit
// uses it. A block that nobody had counts against what user may add; merges have no user.
func (s *Store) keep(ctx context.Context, drive int64, holder, user, hash string, data []byte, numbers bool, knows func(q *conn) (bool, error)) error {
	shared := s.shared()
	if shared != nil {
		shared.cache.trim() // it must not keep new content out
	}
	if err := s.room(); err != nil {
		return err
	}
	small := len(data) <= api.MaxInline
	if !small {
		defer s.stripe(hash)()
	}
	var known, lost bool
	// Whether the upload limit counts it, which must not depend on what the caller cannot see.
	counts := func(q *conn) (bool, error) {
		if user == "" {
			return false, nil
		}
		had, err := knows(q)
		return !had, err
	}
	// Bringing back what was lost adds nothing.
	allowed := func(q *conn, lost bool) error {
		if lost {
			return nil
		}
		if err := q.fits(drive, int64(len(data)), numbers); err != nil {
			return err
		}
		if counted, err := counts(q); err != nil || !counted {
			return err
		}
		return q.allows(user, int64(len(data)), s.now())
	}
	record := func(t *txn, lost bool, store func() error) error {
		if !lost {
			if err := t.fits(drive, int64(len(data)), numbers); err != nil {
				return err
			}
			if counted, err := counts(t.conn); err != nil {
				return err
			} else if counted {
				if err := t.spend(user, int64(len(data)), s.now(), true); err != nil {
					return err
				}
			}
		}
		if err := store(); err != nil {
			return err
		}
		return t.exec(`INSERT INTO uploads (hash, drive, holder, time) VALUES (?, ?, ?, ?) ON CONFLICT DO UPDATE SET time = excluded.time`,
			raw(hash), drive, holder, s.now().UnixNano())
	}
	if shared != nil && !small {
		return shared.keep(ctx, hash, data, "", allowed, record)
	}
	if err := s.read(ctx, func(q *conn) error {
		var err error
		if known, err = q.has(hash); err != nil {
			return err
		}
		if lost, err = q.lost(hash); err != nil {
			return err
		}
		return allowed(q, lost)
	}); err != nil {
		return err
	}
	if !small {
		var there bool
		var err error
		switch {
		case lost: // what is there of it is no good
			err = s.blobs.Delete(ctx, hash)
		case known:
			there, err = s.blobs.Has(ctx, hash, int64(len(data)))
		}
		if err == nil && !there {
			err = s.blobs.Put(ctx, hash, data)
		}
		if err != nil {
			return s.fault(err)
		}
	}
	return s.write(ctx, func(t *txn) error {
		return record(t, lost, func() error {
			if small {
				return keepSmall(t, hash, data)
			}
			if err := t.exec(`INSERT INTO blocks (hash, size) VALUES (?, ?) ON CONFLICT DO NOTHING`, raw(hash), len(data)); err != nil {
				return err
			}
			return t.found(hash)
		})
	})
}

type mergeKey struct{ path, base, theirs, mine string }

type merged struct {
	clear  bool
	size   int64
	blocks []string
	small  map[string][]byte
	why    string // it is not clear
}

// needMerge leaves the transaction to merge content outside it.
type needMerge struct {
	key                mergeKey
	drive              int64
	base, theirs, mine []string
	small              map[string][]byte
}

func (*needMerge) Error() string { return "this commit has to merge first" }

func (c *commit) merged(now, old, want node) (merged, error) {
	key := mergeKey{now.Path, old.CID, now.CID, want.CID}
	if m, ok := c.merges[key]; ok {
		return m, nil
	}
	// With content changed on one side only there is nothing to merge.
	for one, other := range map[string]node{now.CID: want, want.CID: now} {
		if one == old.CID {
			blocks, err := c.blocksOf(other)
			return merged{clear: true, size: other.Size, blocks: blocks}, err
		}
	}
	if name := now.Name; !merge.Can(name, now.Size) || !merge.Can(name, old.Size) || !merge.Can(name, want.Size) {
		if merge.Can(name, 0) {
			return merged{why: "The file is too large to be merged."}, nil
		}
		return merged{why: "Files of this kind are not merged."}, nil
	}
	need := &needMerge{key: key, drive: c.drive, small: c.small}
	var err error
	for _, side := range []struct {
		n    node
		into *[]string
	}{{old, &need.base}, {now, &need.theirs}, {want, &need.mine}} {
		if *side.into, err = c.blocksOf(side.n); err != nil {
			return merged{}, err
		}
	}
	if !c.mergeHere {
		return merged{}, need
	}
	var hashes []string
	for _, hash := range slices.Concat(need.base, need.theirs, need.mine) {
		if _, ok := need.small[hash]; !ok {
			hashes = append(hashes, hash)
		}
	}
	if err := c.s.near(c.t.conn, hashes...); err != nil {
		return merged{}, err
	}
	return c.s.mergeWith(bg, need, c.t.conn, func(string, []byte) error {
		return api.Errorf(api.CodeUnavailable, "Others keep changing %s. Try again in a moment.", now.Path)
	})
}

func (s *Store) merge(ctx context.Context, need *needMerge) (merged, error) {
	var m merged
	var large []func() error
	err := s.read(ctx, func(q *conn) error {
		var err error
		m, err = s.mergeWith(ctx, need, q, func(hash string, data []byte) error {
			large = append(large, func() error { return s.keep(ctx, need.drive, "merge", "", hash, data, false, nil) })
			return nil
		})
		return err
	})
	for _, keep := range large {
		if err == nil {
			err = keep()
		}
	}
	return m, err
}

// mergeWith merges and hands blocks that do not fit in the database to large.
func (s *Store) mergeWith(ctx context.Context, need *needMerge, q *conn, large func(string, []byte) error) (merged, error) {
	var sides [3][]byte
	for i, blocks := range [][]string{need.base, need.theirs, need.mine} {
		for _, hash := range blocks {
			data, ok := need.small[hash]
			if !ok {
				var err error
				if data, err = s.block(ctx, q, hash); err != nil {
					return merged{}, err
				}
			}
			sides[i] = append(sides[i], data...)
		}
	}
	var data []byte
	m := merged{small: map[string][]byte{}}
	if err := protect(func() error {
		if data, m.clear = merge.Merge(need.key.path, sides[0], sides[1], sides[2]); !m.clear {
			m.why = merge.Why(need.key.path, sides[0], sides[1], sides[2])
		}
		return nil
	}); err != nil {
		s.log.Error("merge failed", "error", err)
		m.clear = false
	}
	if !m.clear {
		return m, nil
	}
	m.size = int64(len(data))
	for block := range slices.Chunk(data, api.BlockSize) {
		hash := api.HashBlock(block)
		m.blocks = append(m.blocks, hash)
		if len(block) <= api.MaxInline {
			m.small[hash] = block
		} else if err := large(hash, block); err != nil {
			return merged{}, err
		}
	}
	return m, nil
}

const smallBlock = `SELECT data FROM small WHERE block = (SELECT n FROM blocks WHERE hash = ?)`

// block reads a whole block, checking it.
func (s *Store) block(ctx context.Context, q *conn, hash string) ([]byte, error) {
	var data []byte
	if ok, err := q.get(smallBlock, []any{raw(hash)}, &data); err != nil || ok {
		return data, err
	}
	r, err := s.blobs.Get(ctx, hash, 0, api.BlockSize)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	if data, err = io.ReadAll(r); err != nil {
		return nil, err
	}
	if api.HashBlock(data) != hash {
		return nil, fmt.Errorf("block %s is damaged", hash)
	}
	return data, nil
}
