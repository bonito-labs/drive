package vfs

import (
	"cmp"
	"container/list"
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// data is the bytes of one file on this machine. Blocks that are not here are
// still those of the content below, which only holds while such a block has the
// same length in both.
type data struct {
	name      string
	size      int64
	under     []string // cut short when the file was, and "" while the server could not be asked
	underSize int64    // of the whole content below
	underCID  string
	underSrc  string // and UnderRev: the revision that has that content
	underRev  int64
	blocks    []block
	gens      uint32
	unsynced  bool
	used      time.Time
}

type block struct {
	here bool
	// What was written over a block that could not be had. Not nil means that the
	// block is made of these parts, and of the content below elsewhere.
	parts []span
	gen   uint32 // from data.gens, so that a block never has the same twice
	hash  string // of the bytes here, empty when not known
	sent  bool   // the server has it
}

// span is where bytes in a block start and end.
type span [2]int64

// cover adds a span to sorted spans that do not touch.
func cover(parts []span, s span) []span {
	out := make([]span, 0, len(parts)+1)
	for _, p := range parts {
		if p[1] < s[0] || p[0] > s[1] {
			out = append(out, p)
		} else {
			s = span{min(s[0], p[0]), max(s[1], p[1])}
		}
	}
	if s[0] < s[1] {
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b span) int { return cmp.Compare(a[0], b[0]) })
	return out
}

// clip leaves out what is past the end of a block.
func clip(parts []span, end int64) []span {
	out := make([]span, 0, len(parts))
	for _, p := range parts {
		if p[0] < end {
			out = append(out, span{p[0], min(p[1], end)})
		}
	}
	return out
}

// gaps returns what of [from, to) no part covers.
func gaps(parts []span, from, to int64) []span {
	var out []span
	for _, p := range parts {
		if p[0] > from && from < to {
			out = append(out, span{from, min(p[0], to)})
		}
		from = max(from, p[1])
	}
	if from < to {
		out = append(out, span{from, to})
	}
	return out
}

// next marks a block as changed.
func (d *data) next(b *block) {
	d.gens++
	b.gen, b.hash, b.sent = d.gens, "", false
}

func (d *data) grow(count int64) {
	for int64(len(d.blocks)) < count {
		d.blocks = append(d.blocks, block{here: true})
		d.next(&d.blocks[len(d.blocks)-1])
	}
}

func (d *data) parts() map[int][]span {
	var out map[int][]span
	for i := range d.blocks {
		if d.blocks[i].parts != nil {
			if out == nil {
				out = map[int][]span{}
			}
			out[i] = d.blocks[i].parts
		}
	}
	return out
}

func (d *data) bitmap() []byte {
	bits := make([]byte, (len(d.blocks)+7)/8)
	for i := range d.blocks {
		if d.blocks[i].here {
			bits[i/8] |= 1 << (i % 8)
		}
	}
	return bits
}

// load reads the bitmap back. A crash can come between a change of size and its
// record, but a block whose length changes is always copied here first.
func (d *data) load(bits []byte, parts map[int][]span) {
	d.blocks = make([]block, api.BlockCount(d.size))
	for i := range d.blocks {
		if p, ok := parts[i]; ok && i < len(d.under) {
			d.blocks[i].parts = clip(p, api.BlockLen(d.size, int64(i)))
			continue
		}
		d.blocks[i].here = i/8 < len(bits) && bits[i/8]&(1<<(i%8)) != 0 || i >= len(d.under) ||
			api.BlockLen(d.size, int64(i)) != api.BlockLen(d.underSize, int64(i))
	}
}

// local is how many bytes of the file are on this disk.
func (d *data) local() int64 {
	var n int64
	for i := range d.blocks {
		if d.blocks[i].here {
			n += api.BlockLen(d.size, int64(i))
		}
	}
	return n
}

// unsent is how many bytes of the file the server may not have.
func (d *data) unsent() int64 {
	var n int64
	for i := range d.blocks {
		if b := &d.blocks[i]; !b.sent && (b.here || b.parts != nil) {
			n += api.BlockLen(d.size, int64(i))
		}
	}
	return n
}

// files opens the local bytes, keeping the files used last open.
type files struct {
	dir string
	mu  sync.Mutex
	at  map[string]*list.Element
	lru list.List
	cap int
}

type openFile struct {
	name string
	f    *os.File
	refs int
	gone bool
	at   time.Time
}

func newFiles(dir string) *files {
	return &files{dir: dir, at: map[string]*list.Element{}, cap: 64}
}

func (c *files) path(name string) string { return filepath.Join(c.dir, name) }

// create always makes a new file. A previous file for the same inode may
// still be awaiting removal by the journal, even within one clock tick.
func (c *files) create(prefix string) (*os.File, func(), error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f, err := os.CreateTemp(c.dir, prefix+"-")
	if err != nil {
		return nil, nil, bare(err)
	}
	return c.use(c.keep(f))
}

func (c *files) open(name string) (*os.File, func(), error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el := c.at[name]
	if el == nil {
		f, err := os.OpenFile(c.path(name), os.O_RDWR, 0)
		if err != nil {
			return nil, nil, bare(err)
		}
		el = c.keep(f)
	} else if el.Value.(*openFile).gone {
		return nil, nil, syscall.ENOENT
	}
	return c.use(el)
}

// keep and use are called with c.mu held.
func (c *files) keep(f *os.File) *list.Element {
	name := filepath.Base(f.Name())
	el := c.lru.PushFront(&openFile{name: name, f: f})
	c.at[name] = el
	return el
}

func (c *files) use(el *list.Element) (*os.File, func(), error) {
	o := el.Value.(*openFile)
	o.refs++
	o.at = time.Now()
	c.lru.MoveToFront(el)
	c.trim(c.cap, time.Time{})
	return o.f, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if o.refs--; o.refs == 0 && o.gone {
			if c.at[o.name] != el {
				o.f.Close()
				return
			}
			delete(c.at, o.name)
			held, err := o.f.Stat()
			o.f.Close()
			if current, e := os.Stat(o.f.Name()); err == nil && e == nil && os.SameFile(held, current) {
				os.Remove(o.f.Name())
			}
		}
	}, nil
}

func (c *files) trim(keep int, before time.Time) {
	for el := c.lru.Back(); el != nil; {
		o, next := el.Value.(*openFile), el.Prev()
		if o.refs == 0 && (c.lru.Len() > keep || o.at.Before(before)) {
			c.forget(el, o)
		}
		el = next
	}
}

func (c *files) forget(el *list.Element, o *openFile) {
	c.lru.Remove(el)
	delete(c.at, o.name)
	if o.gone = true; o.refs == 0 {
		o.f.Close()
	}
}

func (c *files) idle(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.trim(c.cap, time.Now().Add(-d))
}

func (c *files) remove(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.at[name]; ok {
		o := el.Value.(*openFile)
		if o.gone {
			return
		}
		if o.refs != 0 {
			// Windows can refuse removal while readers hold the file. Keep
			// the name reserved so another open cannot block the final retry.
			o.gone = true
			c.lru.Remove(el)
			if err := os.Remove(c.path(name)); err == nil || errors.Is(err, os.ErrNotExist) {
				delete(c.at, name)
			}
			return
		}
		c.forget(el, o)
	}
	os.Remove(c.path(name))
}

func (c *files) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.trim(0, time.Time{})
}

// bare returns the error number inside an error, which is all a kernel wants.
func bare(err error) error {
	if err == nil {
		return nil
	}
	var no syscall.Errno
	if errors.As(err, &no) {
		return no
	}
	switch {
	case errors.Is(err, context.Canceled):
		return syscall.EINTR
	case errors.Is(err, context.DeadlineExceeded):
		return syscall.EAGAIN
	}
	switch api.CodeOf(err) {
	case api.CodeForbidden, api.CodeUnauthorized:
		return syscall.EACCES
	case api.CodeFull:
		return syscall.ENOSPC
	case api.CodeTooLarge:
		return syscall.EFBIG
	}
	return syscall.EIO
}

// A program hears of a failed read up to 8 s late, as the kernel of a Mac asks
// again after 4 and then 8 s. Then it reads the page once more. That must not
// start another long wait.
const (
	longFetch  = 3 * time.Second
	failureFor = 10 * time.Second
)

// failure is the error of a fetch that took long, and until when it holds.
type failure struct {
	err   error
	until time.Time
}

// fetch reads one block from the server.
func (f *FS) fetch(ctx context.Context, hash string) ([]byte, error) {
	began := time.Now()
	f.failedMu.Lock()
	last := f.failed[hash]
	f.failedMu.Unlock()
	if began.Before(last.until) {
		return nil, last.err
	}
	data, err := f.fetchNow(ctx, hash)
	now := time.Now()
	f.failedMu.Lock()
	defer f.failedMu.Unlock()
	if err == nil {
		clear(f.failed) // the others can be had again, too
	} else if transient(err) && now.Sub(began) >= longFetch {
		maps.DeleteFunc(f.failed, func(_ string, x failure) bool { return !now.Before(x.until) })
		f.failed[hash] = failure{err, now.Add(failureFor)}
	}
	return data, err
}

func (f *FS) fetchNow(ctx context.Context, hash string) ([]byte, error) {
	r, err := f.drive.ReadBlock(ctx, hash, 0, -1)
	if err != nil {
		f.trouble(err)
		return nil, err
	}
	defer r.Close()
	f.fetched.Add(1)
	data, err := io.ReadAll(io.LimitReader(r, api.BlockSize+1))
	f.fetchedBytes.Add(int64(len(data)))
	return data, err
}

// manifest returns the blocks of some content, asking for revision rev of an entry when it has to.
func (f *FS) manifest(ctx context.Context, cid, id string, rev, size int64) ([]string, error) {
	if size == 0 {
		return nil, nil
	}
	if size <= api.BlockSize {
		return []string{cid}, nil // see api.ContentID
	}
	f.manifestMu.Lock()
	blocks, ok := f.manifests[cid]
	f.manifestMu.Unlock()
	if ok {
		return blocks, nil
	}
	if blocks, ok = f.journal.manifest(ctx, cid); !ok {
		m, err := f.drive.Manifest(ctx, id, rev)
		if err != nil {
			f.trouble(err)
			return nil, err
		}
		if api.ContentID(m.Entry.Size, m.Blocks) != cid || m.Entry.Size != size || int64(len(m.Blocks)) != api.BlockCount(size) {
			return nil, api.Errorf(api.CodeInternal, "The server listed the wrong blocks for %s.", m.Entry.Path)
		}
		blocks = m.Blocks
		f.journal.keepManifest(cid, blocks)
	}
	f.remember(cid, blocks)
	return blocks, nil
}

const maxManifests = 20000

func (f *FS) remember(cid string, blocks []string) {
	f.manifestMu.Lock()
	defer f.manifestMu.Unlock()
	if len(f.manifests) >= maxManifests {
		for k := range f.manifests {
			delete(f.manifests, k)
			if len(f.manifests) < maxManifests*3/4 {
				break
			}
		}
	}
	f.manifests[cid] = blocks
}

// view is where the bytes of a file were at one moment.
type view struct {
	cid, src  string
	rev, size int64
	data      *data
	file      *os.File
	inline    []byte // all of it, when it is on no server
}

func (f *FS) viewOf(n *node) view {
	return view{cid: n.CID, src: n.Src, rev: n.Rev, size: n.size(), data: n.data}
}

// hold is viewOf with the local bytes open, so that they stay while others
// remove the file. The caller holds f.mu, and calls release when done.
func (f *FS) hold(n *node) (v view, release func(), err error) {
	v = f.viewOf(n)
	if v.data == nil {
		return v, func() {}, nil
	}
	v.file, release, err = f.files.open(v.data.name)
	return v, release, err
}

// readView fills p from a view that is held. The caller holds n.io.
func (f *FS) readView(ctx context.Context, v view, p []byte, off int64) (int, error) {
	if off >= v.size {
		return 0, nil
	}
	p = p[:min(int64(len(p)), v.size-off)]
	if v.inline != nil {
		return copy(p, v.inline[off:]), nil
	}
	var blocks []string
	if v.data == nil {
		var err error
		if blocks, err = f.manifest(ctx, v.cid, v.src, v.rev, v.size); err != nil {
			return 0, err
		}
	}
	done := 0
	for done < len(p) {
		at := off + int64(done)
		i, start := at/api.BlockSize, at%api.BlockSize
		part := p[done:min(len(p), done+int(api.BlockSize-start))]
		if v.data == nil {
			if err := f.whole(ctx, blocks[i], api.BlockLen(v.size, i), part, start); err != nil {
				return done, err
			}
		} else {
			b := &v.data.blocks[i]
			if b.here || b.parts != nil {
				if _, err := v.file.ReadAt(part, at); err != nil {
					return done, bare(err)
				}
			}
			if !b.here {
				if err := f.complete(ctx, v.data, i, part, start); err != nil {
					return done, err
				}
			}
		}
		done += len(part)
	}
	return done, nil
}

// whole fills p from a block of the server.
func (f *FS) whole(ctx context.Context, hash string, size int64, p []byte, off int64) error {
	n, err := f.cache.ReadAt(ctx, hash, size, p, off, f.fetch)
	if n == len(p) {
		return nil
	}
	if err == nil || err == io.EOF {
		err = syscall.EIO
	}
	return err
}

// below returns the blocks of the content below d.
func (f *FS) below(ctx context.Context, d *data) ([]string, error) {
	if len(d.under) == 0 || d.under[0] != "" {
		return d.under, nil
	}
	blocks, err := f.manifest(ctx, d.underCID, d.underSrc, d.underRev, d.underSize)
	if err != nil {
		return nil, err
	}
	return blocks[:len(d.under)], nil
}

// complete puts into p, which starts at start in block i, what comes from the content below.
func (f *FS) complete(ctx context.Context, d *data, i int64, p []byte, start int64) error {
	size := api.BlockLen(d.underSize, i)
	for _, gap := range gaps(d.blocks[i].parts, start, min(start+int64(len(p)), size)) {
		blocks, err := f.below(ctx, d)
		if err != nil {
			return err
		}
		if err := f.whole(ctx, blocks[i], size, p[gap[0]-start:gap[1]-start], gap[0]); err != nil {
			return err
		}
	}
	return nil
}

// bring copies what is missing of block i into the local file. The caller holds n.io.
func (f *FS) bring(ctx context.Context, d *data, file *os.File, i int64) error {
	b := &d.blocks[i]
	if b.here {
		return nil
	}
	buf := make([]byte, min(api.BlockLen(d.underSize, i), api.BlockLen(d.size, i)))
	if err := f.complete(ctx, d, i, buf, 0); err != nil {
		return err
	}
	for _, gap := range gaps(b.parts, 0, int64(len(buf))) {
		if _, err := file.WriteAt(buf[gap[0]:gap[1]], i*api.BlockSize+gap[0]); err != nil {
			return bare(err)
		}
	}
	f.mu.Lock()
	if b.here = true; b.parts != nil {
		b.parts = nil
		d.next(b)
	}
	f.mu.Unlock()
	return nil
}

// ready makes block i take a change of some of its bytes. If the rest of it
// cannot be had now, it goes on as parts and is made whole before it is sent.
func (f *FS) ready(ctx context.Context, n *node, d *data, file *os.File, i int64) (changed bool, err error) {
	b := &d.blocks[i]
	if b.here || b.parts != nil {
		return false, nil
	}
	short, cancel := f.patience(ctx)
	defer cancel()
	if err = f.bring(short, d, file, i); err == nil {
		return true, nil
	}
	var local syscall.Errno
	if ctx.Err() != nil || errors.As(err, &local) {
		return false, err
	}
	// The record comes first: without it, bytes that are missing would count as zeros.
	f.mu.Lock()
	b.parts = []span{}
	f.save(n)
	f.mu.Unlock()
	return true, f.journal.flush(false)
}

// patience is how long a program that writes waits for the server.
func (f *FS) patience(ctx context.Context) (context.Context, context.CancelFunc) {
	f.line.mu.Lock()
	defer f.line.mu.Unlock()
	if f.line.state == Connected {
		return context.WithTimeout(ctx, 5*time.Second)
	}
	return context.WithTimeout(ctx, time.Second)
}

// writeData puts p at off. It reports whether what the journal knows of d
// changed. The caller holds n.io; d itself changes under f.mu as well, because
// the journal reads it at any time.
func (f *FS) writeData(ctx context.Context, n *node, d *data, p []byte, off int64) (changed bool, err error) {
	file, release, err := f.files.open(d.name)
	if err != nil {
		return false, err
	}
	defer release()
	end := off + int64(len(p))
	if off > d.size {
		if changed, err = f.resizeData(ctx, n, d, file, off); err != nil {
			return changed, err
		}
	}
	size := max(d.size, end)
	full := func(i int64) bool { return off <= i*api.BlockSize && end >= i*api.BlockSize+api.BlockLen(size, i) }
	first := off / api.BlockSize
	// The last block may grow without being written to.
	for i := min(first, max(0, int64(len(d.blocks))-1)); i < int64(len(d.blocks)) && i*api.BlockSize < end; i++ {
		if full(i) || i < first && api.BlockLen(size, i) == api.BlockLen(d.size, i) {
			continue
		}
		more, err := f.ready(ctx, n, d, file, i)
		if changed = changed || more; err != nil {
			return changed, err
		}
	}
	_, err = file.WriteAt(p, off)
	f.mu.Lock()
	defer f.mu.Unlock()
	d.unsynced = true
	if err != nil {
		// A part may have been written.
		if info, serr := file.Stat(); serr == nil && info.Size() > d.size {
			file.Truncate(d.size)
		}
		for i := first; i < int64(len(d.blocks)) && i*api.BlockSize < end; i++ {
			d.next(&d.blocks[i])
		}
		return changed, bare(err)
	}
	if end > d.size {
		d.size = end
		d.grow(api.BlockCount(end))
	}
	for i := first; i*api.BlockSize < end; i++ {
		b := &d.blocks[i]
		d.next(b)
		at, length := i*api.BlockSize, api.BlockLen(d.size, i)
		if b.parts != nil {
			changed = true
			b.parts = cover(b.parts, span{max(0, off-at), min(length, end-at)})
			if len(gaps(b.parts, 0, length)) > 0 {
				continue
			}
			b.parts = nil
		}
		changed = changed || !b.here
		b.here = true
	}
	return changed, nil
}

func (f *FS) resizeData(ctx context.Context, n *node, d *data, file *os.File, size int64) (changed bool, err error) {
	if size == d.size {
		return false, nil
	}
	// The block where the shorter of the two sizes ends changes its length.
	edge := min(size, d.size)
	i, part := edge/api.BlockSize, edge%api.BlockSize
	if part != 0 {
		if changed, err = f.ready(ctx, n, d, file, i); err != nil {
			return changed, err
		}
	}
	if err := file.Truncate(size); err != nil {
		return changed, bare(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	d.unsynced = true
	count := api.BlockCount(size)
	d.grow(count)
	d.blocks = d.blocks[:count]
	if part != 0 {
		b := &d.blocks[i]
		if d.next(b); b.parts != nil {
			b.parts = clip(b.parts, part)
			if length := api.BlockLen(size, i); length > part {
				b.parts = cover(b.parts, span{part, length}) // zeros
			}
		}
	}
	// A full block before the cut keeps its bytes. Those after it are zeros.
	d.size = size
	d.under = d.under[:min(int64(len(d.under)), count)]
	return true, nil
}

func dataName(ino uint64, n int64) string {
	return strconv.FormatUint(ino, 10) + "-" + strconv.FormatInt(n, 36)
}
