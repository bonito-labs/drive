package store

import (
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

// view is a copy of the database that has the tables of this version. People
// read it after an update of Bonito while the storage cannot be reached, as the
// new tables come to the database itself only with a round that all others get.
type view struct {
	path string
	db   *sql.DB
	used atomic.Int64 // by connections, and once for being the current one
}

// openView runs on the writer.
func (s *Store) openView() (err error) {
	if s.upgraded(); !s.sh.old.Load() {
		return nil // the poller was faster
	}
	if err := s.checkpoint(s.sh.look, "TRUNCATE"); err != nil && !isBusy(err) {
		return err
	}
	f, err := os.CreateTemp(s.dir, workPrefix+"view-*.db")
	if err != nil {
		return err
	}
	v := &view{path: f.Name()}
	v.used.Add(1)
	defer func() {
		if err != nil {
			err = errors.Join(err, v.leave())
		}
	}()
	name := filepath.Join(s.dir, databaseFile)
	if err := errors.Join(f.Close(), os.Remove(v.path), quickCopy(name, v.path)); err != nil {
		return err
	}
	if err := quickCopy(name+"-wal", v.path+"-wal"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := onDatabase(s.sh.ctx, databaseURL(v.path), migrate); err != nil {
		return err
	}
	if v.db, err = sql.Open("sqlite", poolURL(v.path)); err != nil {
		return err
	}
	s.sh.view.Store(v)
	s.sh.set(func(st *SharedState) { st.Upgrade = true })
	return nil
}

func (v *view) leave() error {
	if v.used.Add(-1) > 0 {
		return nil
	}
	var err error
	if v.db != nil {
		err = v.db.Close()
	}
	return errors.Join(err, removeAll(v.path, v.path+"-wal", v.path+"-shm"))
}

// viewing returns nil when the database itself is to be read.
func (s *Store) viewing() *view {
	if s.sh == nil {
		return nil
	}
	for {
		v := s.sh.view.Load()
		if v == nil {
			return nil
		}
		if n := v.used.Load(); n > 0 && v.used.CompareAndSwap(n, n+1) {
			return v
		}
	}
}

// reader connects to what people read now.
func (s *Store) reader(cache int) (*conn, error) {
	v := s.viewing()
	if v == nil {
		return s.connect(cache)
	}
	q, err := connectTo(v.db, cache)
	if err != nil {
		return nil, errors.Join(err, v.leave())
	}
	q.view = v
	return q, nil
}

// renew replaces a reader that is connected to something else than people read now.
func (s *Store) renew(q *conn) (*conn, error) {
	if s.sh == nil || q.view == s.sh.view.Load() {
		return q, nil
	}
	next, err := s.reader(-8 << 10)
	if err != nil {
		return q, err
	}
	if err := next.exec("PRAGMA query_only = 1"); err != nil {
		return q, errors.Join(err, next.close())
	}
	return next, q.close()
}

// upgraded runs on the writer after rounds were written. Once the database has
// the tables of this version, everybody reads it again.
func (s *Store) upgraded() {
	sh := s.sh
	if !sh.old.Load() || sh.look == nil || current(sh.look, s.tables()) != nil {
		return
	}
	sh.old.Store(false)
	sh.set(func(st *SharedState) { st.Upgrade = false })
	v := sh.view.Swap(nil)
	if v == nil {
		return
	}
	if err := v.leave(); err != nil {
		s.log.Warn("closing the copy that was read while offline", "error", err)
	}
	s.stopped.Go(func() { // the idle readers let go of it
		for v.used.Load() > 0 { // one may be in use for long
			for range readerCount {
				select {
				case <-s.readers:
				case <-s.closing:
					return
				}
				q, err := s.renew(s.takeReader(true))
				s.putReader(q)
				if s.fault(err) != nil {
					return
				}
			}
			select {
			case <-time.After(100 * time.Millisecond):
			case <-s.closing:
				return
			}
		}
	})
	sh.before = nil
	s.wakeUp()
	s.log.Info("the shared data has the tables of this version of Bonito")
}
