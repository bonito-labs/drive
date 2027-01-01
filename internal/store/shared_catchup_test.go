package store

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/remote"
	"github.com/bonito-labs/drive/internal/sharedlog"
)

// trip is a way to the storage on which each request takes a while.
type trip struct {
	remote.Objects
	most  int // requests at once, or 0. The storage refuses the others
	tries int // how often a refused one is sent again

	mu     sync.Mutex
	takes  time.Duration
	now    int
	asked  map[string]bool // which rounds
	lists  int             // of rounds
	bytes  int64
	flying int64 // bytes of the rounds that are asked for now
	peak   int64
	before func(name string) error
}

func (w *trip) begin(name string) (end func(), err error) {
	for try := 0; ; try++ {
		w.mu.Lock()
		w.now++
		busy := w.most > 0 && w.now > w.most
		takes, before := w.takes, w.before
		w.mu.Unlock()
		time.Sleep(takes)
		if busy && try < w.tries {
			w.mu.Lock()
			w.now--
			w.mu.Unlock()
			time.Sleep(200 * time.Millisecond << try)
			continue
		}
		if before != nil {
			err = before(name)
		}
		if busy {
			err = remote.ErrUnavailable
		}
		return func() { w.mu.Lock(); w.now--; w.mu.Unlock() }, err
	}
}

func (w *trip) Get(ctx context.Context, name string, offset, length int64) (io.ReadCloser, error) {
	size, _ := w.Objects.Size(ctx, name)
	w.mu.Lock()
	w.flying += size
	w.peak = max(w.peak, w.flying)
	w.mu.Unlock()
	end, err := w.begin(name)
	defer func() { end(); w.mu.Lock(); w.flying -= size; w.mu.Unlock() }()
	if err != nil {
		return nil, err
	} else if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	w.mu.Lock()
	if strings.HasPrefix(name, "log/") {
		w.asked[name] = true
	}
	w.bytes += size
	w.mu.Unlock()
	return w.Objects.Get(ctx, name, offset, length)
}

func (w *trip) List(ctx context.Context, prefix, after string, fn func(remote.Object) error) error {
	end, err := w.begin(prefix)
	defer end()
	if err != nil {
		return err
	}
	if prefix == "log/" {
		w.mu.Lock()
		w.lists++
		w.mu.Unlock()
	}
	return w.Objects.List(ctx, prefix, after, fn)
}

// absent is a computer that was off while another one, which is still there, went on.
type absent struct {
	here  *Store
	d     api.Drive
	dir   string
	way   *trip
	key   string
	drive string
}

// goAway runs in a bubble of synctest, where only the trips take time.
func goAway(t *testing.T, dirs [2]string) *absent {
	t.Helper()
	b := remote.NewMemory()
	a := &absent{dir: dirs[1], way: &trip{Objects: b, asked: map[string]bool{}}}
	a.here = a.open(t, dirs[0], b)
	made, err := a.here.Setup(bg, "Ada", "laptop")
	check(t, err)
	a.key = made.Secret
	who, err := a.here.Account(a.key, "")
	check(t, err)
	info, err := who.CreateDrive(bg, "Work")
	check(t, err)
	a.drive = info.ID
	a.d, err = who.Open(bg, info.ID)
	check(t, err)
	check(t, a.open(t, a.dir, a.way).Close())
	return a
}

func (a *absent) open(t *testing.T, dir string, objects remote.Objects) *Store {
	t.Helper()
	log, err := sharedlog.Open(bg, objects, sharedlog.Options{})
	check(t, err)
	s, err := Open(dir, Options{Shared: log, Log: quiet()})
	check(t, err)
	t.Cleanup(func() { s.Close() })
	return s
}

func (a *absent) saves(t *testing.T, n, size int) {
	t.Helper()
	for range n {
		save(t, a.d, api.NewKey()+".txt", 0, send(t, a.d, noise(size)))
	}
}

type catchUpStats struct {
	took         time.Duration
	asked, lists int
	bytes, peak  int64
}

// back opens the computer without letting it catch up, and then sees what that takes.
func (a *absent) back(t *testing.T) (*Store, catchUpStats) {
	t.Helper()
	w := a.way
	w.mu.Lock()
	w.before = func(name string) error {
		if strings.HasPrefix(name, "log/") {
			return remote.ErrUnavailable
		}
		return nil
	}
	w.mu.Unlock()
	s := a.open(t, a.dir, w)
	w.mu.Lock()
	w.before, w.takes, w.lists, w.bytes, w.peak = nil, 100*time.Millisecond, 0, 0, 0
	clear(w.asked)
	w.mu.Unlock()
	start := time.Now()
	check(t, s.call(bg, func() error { return s.catchUp(nil) }))
	took := time.Since(start)
	// The poller can keep reading after catchUp returns. Capture all counters
	// under the same lock that Get and List use to update them.
	w.mu.Lock()
	defer w.mu.Unlock()
	return s, catchUpStats{
		took: took, asked: len(w.asked), lists: w.lists,
		bytes: w.bytes, peak: w.peak,
	}
}

func bubble(t *testing.T, fn func(t *testing.T, dirs [2]string)) {
	dirs := [2]string{t.TempDir(), t.TempDir()}
	synctest.Test(t, func(t *testing.T) { fn(t, dirs) })
}

func TestSharedCatchesUpInFewTrips(t *testing.T) {
	bubble(t, func(t *testing.T, dirs [2]string) {
		a := goAway(t, dirs)
		a.saves(t, 200, 300)
		s, stats := a.back(t)
		if stats.took > 1300*time.Millisecond || stats.lists != 1 || stats.asked > 210 {
			t.Errorf("200 rounds took %v, %d listings and asked for %d rounds", stats.took, stats.lists, stats.asked)
		}
		equalAll(t, a.here, s)
	})
}

// Whoever missed little asks for no more than before.
func TestSharedCatchesUpWithLittle(t *testing.T) {
	for missed, asks := range map[int]int{0: 1, 1: 3, 3: 7, 8: 15, 14: 15} {
		t.Run(fmt.Sprint(missed), func(t *testing.T) {
			bubble(t, func(t *testing.T, dirs [2]string) {
				a := goAway(t, dirs)
				a.saves(t, missed, 300)
				s, stats := a.back(t)
				if stats.asked != asks || stats.lists != 0 {
					t.Errorf("it asked for %d rounds instead of %d, with %d listings", stats.asked, asks, stats.lists)
				}
				equalAll(t, a.here, s)
			})
		})
	}
}

// Storage that takes few requests at once costs a little time once and no more.
func TestSharedCatchesUpWhereRequestsAreLimited(t *testing.T) {
	for _, tries := range []int{0, 3} {
		t.Run(fmt.Sprint("tries again ", tries), func(t *testing.T) {
			bubble(t, func(t *testing.T, dirs [2]string) {
				a := goAway(t, dirs)
				a.saves(t, 300, 300)
				a.way.most, a.way.tries = readAhead, tries
				s, stats := a.back(t)
				if at := s.Shared(); at.Offline || at.Seq != a.here.Shared().Seq {
					t.Errorf("%+v", at)
				}
				if stats.took > 6*time.Second { // 4 without reading more than 8 at once
					t.Errorf("it took %v", stats.took)
				}
				equalAll(t, a.here, s)
			})
		})
	}
}

// A snapshot check at startup can be using the last request the bucket allows.
func TestSharedCatchesUpDuringSnapshotCheck(t *testing.T) {
	for _, tc := range []struct {
		name    string
		limit   int
		offline bool
	}{
		{"spare capacity", 0, false},
		{"one slot", 1, false},
		{"still unavailable", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bubble(t, func(t *testing.T, dirs [2]string) {
				a := goAway(t, dirs)
				s := a.open(t, a.dir, a.way)
				synctest.Wait()
				a.saves(t, 2, 300)

				entered, release := make(chan struct{}), make(chan struct{})
				var reads atomic.Int32
				w := a.way
				w.mu.Lock()
				w.most = tc.limit
				w.before = func(name string) error {
					if name == "snapshots/" {
						close(entered)
						<-release
					}
					if strings.HasPrefix(name, "log/") {
						reads.Add(1)
						if tc.offline {
							return remote.ErrUnavailable
						}
					}
					return nil
				}
				w.mu.Unlock()
				checked, refreshed := make(chan error, 1), make(chan error, 1)
				go func() { checked <- s.snapshotIfDue(bg, true) }()
				select {
				case <-entered:
				case err := <-checked:
					t.Fatalf("snapshot check finished before listing snapshots: %v", err)
				}
				if tc.limit > 0 && !tc.offline {
					// A refused poll during the lookup must not mark the drive offline.
					time.Sleep(pollEvery)
					synctest.Wait()
					if reads.Load() != 1 || s.Shared().Offline {
						t.Errorf("after %d poll requests: %+v", reads.Load(), s.Shared())
					}
				}
				go func() { refreshed <- s.Refresh(bg) }()
				synctest.Wait()
				finished := len(refreshed) != 0
				close(release)
				check(t, <-checked)
				err := <-refreshed
				if finished != (tc.limit == 0) {
					t.Errorf("refresh finished before snapshot check: %v", finished)
				}
				if tc.offline {
					if err == nil || !s.Shared().Offline || reads.Load() != 2 {
						t.Errorf("after %d refusals: %v, %+v", reads.Load(), err, s.Shared())
					}
					return
				}
				check(t, err)
				equalAll(t, a.here, s)
			})
		})
	}
}

// A request limit applies to the whole bucket. Another computer can be
// reading while this one tries to catch up, even on an ordinary batch.
func TestSharedCatchesUpAlongsideOtherReaders(t *testing.T) {
	for _, free := range []int{readAhead - 1, 3, 1} {
		t.Run(fmt.Sprint("free ", free), func(t *testing.T) {
			bubble(t, func(t *testing.T, dirs [2]string) {
				a := goAway(t, dirs)
				a.saves(t, 24, 300)
				a.way.most = readAhead
				for range readAhead - free {
					end, err := a.way.begin("other reader")
					check(t, err)
					defer end()
				}
				s, _ := a.back(t)
				if at := s.Shared(); at.Offline || at.Seq != a.here.Shared().Seq {
					t.Errorf("%+v", at)
				}
				equalAll(t, a.here, s)
			})
		})
	}
}

// Later rounds may be readable even when one stays unavailable. Never
// skip the gap or keep trying it in a large batch forever.
func TestSharedCatchUpStopsAtUnavailableRound(t *testing.T) {
	bubble(t, func(t *testing.T, dirs [2]string) {
		a := goAway(t, dirs)
		missing := a.here.Shared().Seq + 5
		name := fmt.Sprintf("log/%019d", missing)
		a.saves(t, 12, 300)
		s := a.open(t, a.dir, &trip{
			Objects: a.way.Objects, asked: map[string]bool{}, takes: 100 * time.Millisecond,
			before: func(key string) error {
				if key == name {
					return remote.ErrUnavailable
				}
				return nil
			},
		})
		if at := s.Shared(); !at.Offline || at.Seq != missing-1 {
			t.Fatalf("could not read round %d, stopped at %+v", missing, at)
		}
		check(t, s.Close())
		s, _ = a.back(t)
		equalAll(t, a.here, s)
	})
}

// Large rounds after many small ones are neither all in memory at once nor
// loaded again and again.
func TestSharedCatchesUpWithLargeRounds(t *testing.T) {
	for name, c := range map[string]struct{ large, size int }{"whole": {16, 2 << 20}, "in parts": {6, 9 << 20}} {
		t.Run(name, func(t *testing.T) {
			large, size := c.large, c.size
			bubble(t, func(t *testing.T, dirs [2]string) {
				a := goAway(t, dirs)
				a.saves(t, 20, 300)
				for i := range large {
					check(t, a.here.write(bg, func(x *txn) error {
						return x.exec(`INSERT INTO meta (key, value) VALUES (?, randomblob(?))`, fmt.Sprint("large ", i), size)
					}))
				}
				s, stats := a.back(t)
				if most := int64(2*large) * int64(size); stats.bytes > most {
					t.Errorf("%d MB were loaded for %d MB", stats.bytes>>20, large*size>>20)
				}
				if stats.peak > int64(readAhead)*int64(size)*5/4 {
					t.Errorf("%d MB came at once", stats.peak>>20)
				}
				equalAll(t, a.here, s)
			})
		})
	}
}

// The connection breaks in the middle, and the computer starts again. What it
// then changes without having seen the newest version becomes a copy.
func TestSharedCatchesUpAfterACut(t *testing.T) {
	bubble(t, func(t *testing.T, dirs [2]string) {
		a := goAway(t, dirs)
		first := save(t, a.d, "plan.txt", 0, send(t, a.d, []byte("first")))
		a.saves(t, 60, 300)
		save(t, a.d, "plan.txt", first.Rev, send(t, a.d, []byte("theirs")))
		a.saves(t, 60, 300)
		s := a.open(t, a.dir, &trip{Objects: a.way.Objects, asked: map[string]bool{}, before: func(name string) error {
			if name > "log/0000000000000000050" && name < "log/1" {
				return remote.ErrUnavailable
			}
			return nil
		}})
		if at := s.Shared(); !at.Offline || at.Seq < 40 || at.Seq > 50 {
			t.Fatalf("%+v", at)
		}
		check(t, s.Close())
		s, _ = a.back(t)
		who, err := s.Account(a.key, "")
		check(t, err)
		d, err := who.Open(bg, a.drive)
		check(t, err)
		made, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: "plan.txt", Base: first.Rev, Content: send(t, d, []byte("mine")), OnConflict: api.Copy}}})
		check(t, err)
		if made.Results[0].Copy == nil || textOf(t, d, "plan.txt") != "theirs" || textOf(t, d, made.Results[0].Copy.Path) != "mine" {
			t.Errorf("%+v", made)
		}
		equalAll(t, a.here, s)
	})
}

// A round among many that are read at once is damaged or gone.
func TestSharedCatchesUpPastDamage(t *testing.T) {
	for _, gone := range []bool{false, true} {
		t.Run(fmt.Sprint("gone ", gone), func(t *testing.T) {
			bubble(t, func(t *testing.T, dirs [2]string) {
				a := goAway(t, dirs)
				a.saves(t, 60, 300)
				a.here.sh.saving.Lock()
				err := a.here.snapshot(bg)
				a.here.sh.saving.Unlock()
				check(t, err)
				a.saves(t, 60, 300)
				if gone {
					for n := range 45 {
						check(t, a.way.Objects.Delete(bg, fmt.Sprintf("log/%019d", n+1)))
					}
					check(t, a.way.Objects.Put(bg, fmt.Sprintf("floor/%019d", 45), []byte("x")))
				} else {
					check(t, a.way.Objects.Put(bg, fmt.Sprintf("log/%019d", 45), noise(3000)))
				}
				s, _ := a.back(t)
				equalAll(t, a.here, s)
			})
		})
	}
}
