package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// holdReaders keeps n readers in use until the returned function is called.
func holdReaders(t *testing.T, s *Store, n int) (seen map[*conn]bool, release func()) {
	t.Helper()
	seen = map[*conn]bool{}
	var mu sync.Mutex
	var held, done sync.WaitGroup
	enough := make(chan struct{})
	held.Add(n)
	for range n {
		done.Go(func() {
			err := s.read(bg, func(q *conn) error {
				mu.Lock()
				seen[q] = true
				mu.Unlock()
				held.Done()
				<-enough
				return nil
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
	held.Wait()
	release = sync.OnceFunc(func() { close(enough); done.Wait() })
	t.Cleanup(release)
	return seen, release
}

func TestReadsReuseTheWarmReader(t *testing.T) {
	s := fresh(t)
	for _, busy := range []int{0, 3} {
		_, release := holdReaders(t, s, busy)
		used := map[*conn]bool{}
		for range 3 * readerCount {
			must(t, s.read(bg, func(q *conn) error { used[q] = true; return nil }))
		}
		if len(used) != 1 {
			t.Errorf("reads one after another used %d readers while %d were busy", len(used), busy)
		}
		release()
	}
	seen, release := holdReaders(t, s, readerCount)
	if len(seen) != readerCount {
		t.Errorf("%d readers for %d reads at once", len(seen), readerCount)
	}
	release()
}

func TestReadsWaitForAReader(t *testing.T) {
	s := fresh(t)
	seen, release := holdReaders(t, s, readerCount)

	// Those that give up take no reader with them.
	ctx, cancel := context.WithCancel(bg)
	left := make(chan error, 2*readerCount)
	for range cap(left) {
		go func() { left <- s.read(ctx, func(*conn) error { return nil }) }()
	}
	const waiting = 4 * readerCount
	served := make(chan error, waiting)
	for range waiting {
		go func() {
			served <- s.read(bg, func(q *conn) error {
				if !seen[q] {
					return errors.New("a reader from nowhere")
				}
				return nil
			})
		}()
	}
	time.Sleep(20 * time.Millisecond)
	cancel()
	for range cap(left) {
		if err := <-left; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
	release()
	for range waiting {
		select {
		case err := <-served:
			must(t, err)
		case <-time.After(20 * time.Second):
			t.Fatal("a read still waits")
		}
	}

	// Cancelled at any moment while others read.
	var all sync.WaitGroup
	for range 4 * readerCount {
		all.Go(func() {
			for i := range 50 {
				ctx, cancel := context.WithTimeout(bg, time.Duration(i)*20*time.Microsecond)
				err := s.read(ctx, func(q *conn) error { return q.exec("SELECT 1") })
				cancel()
				if err != nil && !errors.Is(err, context.DeadlineExceeded) {
					t.Error(err)
				}
			}
		})
	}
	all.Wait()
	if seen, release := holdReaders(t, s, readerCount); len(seen) != readerCount {
		t.Errorf("%d readers are left", len(seen))
	} else {
		release()
	}
}

func TestCloseWithReadsWaiting(t *testing.T) {
	s := open(t, t.TempDir())
	_, release := holdReaders(t, s, readerCount)
	waiting := make(chan error, readerCount)
	for range cap(waiting) {
		go func() { waiting <- s.read(bg, func(*conn) error { return nil }) }()
	}
	time.Sleep(20 * time.Millisecond)
	ended := make(chan error, 1)
	go func() { ended <- s.Close() }()
	for range cap(waiting) {
		if err := <-waiting; api.CodeOf(err) != api.CodeUnavailable {
			t.Fatal(err)
		}
	}
	release()
	select {
	case err := <-ended:
		must(t, err)
	case <-time.After(20 * time.Second):
		t.Fatal("the store does not close")
	}
	if len(s.idle) != 0 || s.opened != 0 {
		t.Fatalf("%d readers idle and %d open after closing", len(s.idle), s.opened)
	}
}

// Readers that nobody needs for long hold no snapshot, and read what is there later.
func TestIdleReadersFollowTheDatabase(t *testing.T) {
	s := fresh(t)
	const count = "SELECT * FROM looked"
	columns := func(q *conn) (rows, columns int, err error) {
		err = q.each(count, nil, func(r *sql.Rows) (bool, error) {
			names, err := r.Columns()
			rows, columns = rows+1, len(names)
			return true, err
		})
		return rows, columns, err
	}
	change := func(text string) {
		t.Helper()
		must(t, s.write(bg, func(tx *txn) error { return tx.exec(text) }))
	}
	everyReader := func(wantRows, wantColumns int) {
		t.Helper()
		var held, done sync.WaitGroup
		held.Add(readerCount)
		for range readerCount {
			done.Go(func() {
				err := s.read(bg, func(q *conn) error {
					held.Done()
					held.Wait()
					rows, cols, err := columns(q)
					if err == nil && (rows != wantRows || cols != wantColumns) {
						err = fmt.Errorf("%d rows of %d columns, want %d of %d", rows, cols, wantRows, wantColumns)
					}
					return err
				})
				if err != nil {
					t.Error(err)
				}
			})
		}
		done.Wait()
	}
	change("CREATE TABLE looked (a INTEGER)")
	change("INSERT INTO looked VALUES (1)")
	everyReader(1, 1)
	for range 5 {
		change("INSERT INTO looked VALUES (2)")
		must(t, s.read(bg, func(q *conn) error { _, _, err := columns(q); return err }))
	}
	q, err := s.connect(-1 << 10)
	must(t, err)
	defer q.close()
	var busy, logged, moved int
	_, err = q.get("PRAGMA wal_checkpoint(TRUNCATE)", nil, &busy, &logged, &moved)
	must(t, err)
	if busy != 0 || logged != 0 {
		t.Fatalf("an idle reader holds the log back: busy %d, %d pages in the log, %d moved", busy, logged, moved)
	}
	change("ALTER TABLE looked ADD COLUMN b INTEGER")
	everyReader(6, 2)
}
