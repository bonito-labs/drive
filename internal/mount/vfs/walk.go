package vfs

import (
	"context"
	"sync"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/mount/blocks"
)

const (
	walkGap   = time.Second            // small files read further apart are not one search
	walkStart = 16                     // files got at once, doubled for each time more are needed
	walkSlow  = 300 * time.Millisecond // an answer that takes longer makes the next one smaller
	walkLook  = 4096                   // entries looked at to find that many
	walkMost  = 4                      // requests at once
	walkRest  = 5 * time.Second        // after one that failed
)

// walk notices a program that reads many small files, as a search does, and
// gets those that come next in the tree with few requests.
type walk struct {
	mu    sync.Mutex
	last  time.Time
	seen  int // files read in a row that were not here
	size  int
	going int
	rest  time.Time
	next  map[string]*node // by content that shows, when it is read, that more is needed soon
}

// pass is told of each read of a small file that has no local bytes.
func (f *FS) pass(n *node, cid string, now time.Time) {
	w := &f.walk
	here := f.cache.Has(cid)
	w.mu.Lock()
	from, more := w.next[cid]
	delete(w.next, cid)
	switch {
	case more:
	case here:
		w.mu.Unlock()
		return
	default:
		if now.Sub(w.last) > walkGap {
			w.seen, w.size, w.next = 0, walkStart, map[string]*node{}
		}
		w.seen++
		from, more = n, w.seen > 2
	}
	w.last = now
	if !more || w.going == walkMost || now.Before(w.rest) {
		w.mu.Unlock()
		return
	}
	size := w.size
	w.size = min(2*w.size, api.MaxReadBlocks)
	w.going++
	w.mu.Unlock()

	want, last := f.upcoming(from, size)
	asked := 0
	if len(want) > 0 {
		w.mu.Lock()
		w.next[want[len(want)/2].Hash] = last
		w.mu.Unlock()
		asked = f.cache.Gather(want, f.fetchMany, f.walked)
	}
	if asked == 0 {
		f.walked(nil)
	}
}

func (f *FS) walked(err error) {
	w := &f.walk
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.going--; err != nil {
		w.rest = time.Now().Add(walkRest)
	}
}

func (f *FS) fetchMany(ctx context.Context, hashes []string) ([][]byte, error) {
	start := time.Now()
	got, err := api.ReadBlocks(ctx, f.drive, hashes)
	if w := &f.walk; time.Since(start) > walkSlow {
		w.mu.Lock()
		w.size = max(walkStart, w.size/4)
		w.mu.Unlock()
	}
	for _, data := range got {
		f.fetched.Add(1)
		f.fetchedBytes.Add(int64(len(data)))
	}
	return got, err
}

// upcoming returns small files that are not here and likely to be read after n:
// the others of its folder, then those of the folders that come next. last is
// the last of them.
func (f *FS) upcoming(n *node, count int) (want []blocks.Block, last *node) {
	f.mu.Lock()
	defer f.mu.Unlock()
	dir := f.nodes[n.Parent]
	if dir == nil || !n.shown() {
		return nil, nil
	}
	looked, bytes := 0, int64(0)
	take := func(files []*node) (more bool) {
		for _, c := range files {
			if looked++; looked > walkLook {
				return false
			}
			if c.Folder || c.data != nil || c.Size == 0 || c.Size > api.MaxInline || f.cache.Has(c.CID) {
				continue
			}
			if len(want) == count || bytes+c.Size > api.MaxReadBytes {
				return false
			}
			bytes += c.Size
			want, last = append(want, blocks.Block{Hash: c.CID, Size: c.Size}), c
		}
		return true
	}
	at := dir.position(n.Ino + 1)
	more := take(dir.listed()[at:]) && take(dir.listed()[:at])
	for dir = f.nextFolder(dir); more && dir != nil; dir = f.nextFolder(dir) {
		more = take(dir.listed())
	}
	return want, last
}

// nextFolder goes over the tree the way a search does: into a folder first, then on.
func (f *FS) nextFolder(d *node) *node {
	from := 0
	for {
		for _, c := range d.listed()[from:] {
			if c.Folder {
				return c
			}
		}
		up := f.nodes[d.Parent]
		if up == nil || d == f.root {
			return nil
		}
		d, from = up, up.position(d.Ino+1)
	}
}
