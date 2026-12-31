package store

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/remote"
)

// slowLine is a bucket whose downloads share one connection of rate bytes a second.
type slowLine struct {
	remote.Objects
	b       *sharedBlocks
	objects map[string][]byte
	rate    int

	mu     sync.Mutex
	active map[string]bool
	sent   int
	asked  []int64 // the offsets
}

type slowReader struct {
	ctx  context.Context
	line *slowLine
	name string
	left []byte
}

const slowPart = 4 << 10

func (l *slowLine) Get(ctx context.Context, name string, offset, _ int64) (io.ReadCloser, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.active[name] = true
	l.asked = append(l.asked, offset)
	return &slowReader{ctx, l, name, l.objects[name][offset:]}, nil
}

func (r *slowReader) Read(p []byte) (int, error) {
	if len(r.left) == 0 {
		return 0, io.EOF
	}
	n := min(len(p), len(r.left), slowPart)
	r.line.mu.Lock()
	wait := time.Duration(len(r.line.active)*n) * time.Second / time.Duration(r.line.rate)
	r.line.mu.Unlock()
	select {
	case <-time.After(wait):
	case <-r.ctx.Done():
		return 0, r.ctx.Err()
	}
	copy(p, r.left[:n])
	r.left = r.left[n:]
	r.line.mu.Lock()
	r.line.sent += n
	r.line.mu.Unlock()
	return n, nil
}

func (r *slowReader) Close() error {
	r.line.mu.Lock()
	defer r.line.mu.Unlock()
	delete(r.line.active, r.name)
	return nil
}

func (l *slowLine) now() (active, sent int) {
	synctest.Wait()
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.active), l.sent
}

// onLine runs fn on a fake clock, with n blocks of size bytes in the bucket.
func onLine(t *testing.T, rate, n, size int, fn func(t *testing.T, l *slowLine, hashes []string)) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "names")
	synctest.Test(t, func(t *testing.T) {
		db, err := sql.Open("sqlite", databaseURL(file))
		must(t, err)
		defer db.Close()
		_, err = db.Exec(`CREATE TABLE blocks (n INTEGER, hash BLOB); CREATE TABLE named (block INTEGER, name TEXT)`)
		must(t, err)
		l := &slowLine{objects: map[string][]byte{}, rate: rate, active: map[string]bool{}}
		var hashes []string
		for i := range n {
			data := noise(size)
			hash := api.HashBlock(data)
			hashes, l.objects[hash] = append(hashes, hash), data
			_, err = db.Exec(`INSERT INTO blocks VALUES (?, ?)`, i, raw(hash))
			must(t, err)
			_, err = db.Exec(`INSERT INTO named VALUES (?, ?)`, i, hash)
			must(t, err)
		}
		l.b = newSharedBlocks(&Store{db: db}, l, nil)
		fn(t, l, hashes)
	})
}

func (l *slowLine) load(t *testing.T, ctx context.Context, hash string) {
	if data, err := l.b.load(ctx, hash); err != nil || !bytes.Equal(data, l.objects[hash]) {
		t.Errorf("%d bytes, %v", len(data), err)
	}
}

// index loads all of them for the index, as many side by side as it does.
func (l *slowLine) index(t *testing.T, hashes []string) *sync.WaitGroup {
	var all sync.WaitGroup
	next := make(chan string, len(hashes))
	for _, hash := range hashes {
		next <- hash
	}
	close(next)
	for range 8 {
		all.Go(func() {
			for hash := range next {
				l.load(t, context.WithValue(t.Context(), givesWay{}, true), hash)
			}
		})
	}
	return &all
}

func TestIndexDownloadsGiveWay(t *testing.T) {
	const size = 2 << 20
	onLine(t, 8<<20, 9, size, func(t *testing.T, l *slowLine, hashes []string) {
		all := l.index(t, hashes[:8])
		time.Sleep(500 * time.Millisecond)
		if active, _ := l.now(); active != 8 {
			t.Errorf("%d downloads for the index alone", active)
		}
		var open sync.WaitGroup
		began := time.Now()
		open.Go(func() { l.load(t, t.Context(), hashes[8]) })
		time.Sleep(10 * time.Millisecond)
		if active, _ := l.now(); active != 2 {
			t.Errorf("%d downloads while somebody waits for one of them", active)
		}
		open.Wait()
		if took := time.Since(began); took > 600*time.Millisecond {
			t.Errorf("a file that takes 250ms alone took %v", took)
		}
		time.Sleep(quietFor / 2)
		if active, _ := l.now(); active != 1 {
			t.Errorf("%d downloads right after it", active)
		}
		time.Sleep(quietFor)
		if active, _ := l.now(); active < 3 {
			t.Errorf("%d downloads once it is quiet", active)
		}
		all.Wait()
		if _, sent := l.now(); sent > 9*size+8*slowPart {
			t.Errorf("%d bytes came for %d", sent, 9*size)
		}
	})
}

func TestIndexDownloadThatSomebodyWantsGoesOn(t *testing.T) {
	onLine(t, 8<<20, 8, 1<<20, func(t *testing.T, l *slowLine, hashes []string) {
		all := l.index(t, hashes)
		time.Sleep(500 * time.Millisecond)
		l.now()
		var open sync.WaitGroup
		for _, hash := range hashes[:3] {
			open.Go(func() { l.load(t, t.Context(), hash) })
		}
		time.Sleep(10 * time.Millisecond)
		if active, _ := l.now(); active < 3 || active > 4 {
			t.Errorf("%d downloads for three files that somebody waits for and the index", active)
		}
		open.Wait()
		all.Wait()
		if _, sent := l.now(); sent > 8<<20+8*slowPart {
			t.Errorf("%d bytes came for %d", sent, 8<<20)
		}
	})
}

func TestIndexFinishesWhileSomebodyAlwaysReads(t *testing.T) {
	onLine(t, 8<<20, 21, 1<<20, func(t *testing.T, l *slowLine, hashes []string) {
		ctx, stop := context.WithCancel(t.Context())
		var reads sync.WaitGroup
		for range 2 {
			reads.Go(func() {
				for ctx.Err() == nil {
					if _, err := l.b.load(ctx, hashes[20]); err != nil && ctx.Err() == nil {
						t.Error(err)
						return
					}
				}
			})
		}
		time.Sleep(time.Second)
		began := time.Now()
		l.index(t, hashes[:20]).Wait()
		// It has half of the line, on which all this takes 2.5 seconds alone.
		if took := time.Since(began); took > 8*time.Second {
			t.Errorf("the index took %v", took)
		}
		stop()
		reads.Wait()
	})
}

func TestIndexTakesOneDownloadOnANarrowLine(t *testing.T) {
	onLine(t, 100<<10, 60, 100<<10, func(t *testing.T, l *slowLine, hashes []string) {
		all := l.index(t, hashes)
		time.Sleep(10 * time.Second)
		for range 25 {
			if active, _ := l.now(); active > 1 {
				t.Errorf("%d downloads", active)
			}
			time.Sleep(time.Second)
		}
		all.Wait()
	})
	onLine(t, 1<<20, 60, 100<<10, func(t *testing.T, l *slowLine, hashes []string) {
		all := l.index(t, hashes)
		time.Sleep(3 * time.Second)
		if active, _ := l.now(); active < 8 {
			t.Errorf("%d downloads on a line that is not narrow", active)
		}
		all.Wait()
	})
}

func TestIndexDownloadThatWaitsCanBeCancelled(t *testing.T) {
	onLine(t, 1<<20, 4, 4<<20, func(t *testing.T, l *slowLine, hashes []string) {
		ctx, stop := context.WithCancel(context.WithValue(t.Context(), givesWay{}, true))
		var all sync.WaitGroup
		for _, hash := range hashes[:3] {
			all.Go(func() {
				if _, err := l.b.load(ctx, hash); err == nil {
					t.Error("not cancelled")
				}
			})
		}
		time.Sleep(time.Second)
		l.now()
		all.Go(func() { l.load(t, t.Context(), hashes[3]) })
		time.Sleep(time.Second)
		stop()
		time.Sleep(time.Millisecond)
		if active, _ := l.now(); active != 1 {
			t.Errorf("%d downloads after the index gave up", active)
		}
		all.Wait()
		// Nothing is left behind that would hold back the next ones.
		time.Sleep(quietFor)
		next := l.index(t, hashes[:3])
		time.Sleep(time.Millisecond)
		if active, _ := l.now(); active != 3 {
			t.Errorf("%d downloads", active)
		}
		next.Wait()
		if v := &l.b.lane; v.others != 0 || v.active != 0 || v.going != nil {
			t.Errorf("%d wait, %d active", v.others, v.active)
		}
	})
}
