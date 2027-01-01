package store

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/bonito-labs/drive/internal/sharedlog"
)

const (
	lockByte   = 1 << 30 // SQLite keeps the page with this byte empty
	workPrefix = "work-"
)

// shape is how large a database is.
type shape struct {
	pageSize int
	pages    uint32
}

func (s shape) empty(pgno uint32) bool { return int64(pgno) == lockByte/int64(s.pageSize)+1 }

func (q *conn) shape() (s shape, err error) {
	if _, err = q.get(`PRAGMA page_size`, nil, &s.pageSize); err == nil {
		_, err = q.get(`PRAGMA page_count`, nil, &s.pages)
	}
	return s, err
}

// rawPage reads a page as it is in the file.
func (q *conn) rawPage(pgno uint32, size int) ([]byte, error) {
	var data []byte
	if _, err := q.get(`SELECT data FROM sqlite_dbpage WHERE pgno = ?`, []any{pgno}, &data); err != nil {
		return nil, fmt.Errorf("page %d: %w", pgno, err)
	}
	if len(data) != size {
		return nil, fmt.Errorf("page %d has %d bytes, expected %d", pgno, len(data), size)
	}
	return data, nil
}

// snapshot runs fn while q sees one state.
func (q *conn) snapshot(fn func() error) error {
	if err := q.exec("BEGIN"); err != nil {
		return err
	}
	defer q.exec("ROLLBACK")
	return fn()
}

// samePage compares two copies of a page. SQLite writes a counter and its own
// version into the first one at a commit.
func samePage(pgno uint32, a, b []byte) bool {
	if pgno != 1 {
		return bytes.Equal(a, b)
	}
	return len(a) == len(b) && len(a) >= 100 && bytes.Equal(a[:24], b[:24]) && bytes.Equal(a[28:92], b[28:92]) && bytes.Equal(a[100:], b[100:])
}

// patch writes pages into a database in one transaction. SQLite does not notice
// what changes below its tables, so q must not be used to read any.
func patch(q *conn, pages uint32, each func(put func(pgno uint32, data []byte) error) error) error {
	const put = `INSERT INTO sqlite_dbpage (pgno, data) VALUES (?, ?)`
	var before shape
	err := q.commit(func() (err error) {
		if before, err = q.shape(); err != nil {
			return err
		}
		// SQLite reads the schema again once the first page tells of a new one,
		// so the others have to be there by then.
		var first []byte
		if err := each(func(pgno uint32, data []byte) error {
			if pgno == 1 {
				first = data
				return nil
			}
			return q.exec(put, pgno, data)
		}); err != nil || first == nil {
			return err
		}
		return q.exec(put, 1, first)
	})
	if err == nil && before.pages > pages {
		// The database ends there already. This only shortens the file.
		err = q.commit(func() error { return q.exec(put, pages+1, nil) })
	}
	return err
}

// commit runs fn in a transaction. It first forgets the pages that q knows,
// since SQLite keeps what it made out of them when patch changes them.
func (q *conn) commit(fn func() error) error {
	if err := errors.Join(q.exec("PRAGMA shrink_memory"), q.exec("BEGIN IMMEDIATE")); err != nil {
		return err
	}
	err := fn()
	if err == nil {
		err = q.exec("COMMIT")
	}
	if err != nil {
		q.exec("ROLLBACK")
	}
	return err
}

func patchRound(q *conn, r sharedlog.Round) error {
	return patch(q, r.Pages, func(put func(uint32, []byte) error) error {
		for _, p := range r.Changed {
			if err := put(p.No, p.Data); err != nil {
				return err
			}
		}
		return nil
	})
}

// patchFrom makes the pages of set in q what they are in another database, and
// so all of it when nothing else differs.
func patchFrom(q, from *conn, set pageSet) error {
	return from.snapshot(func() error {
		want, err := from.shape()
		if err != nil {
			return err
		}
		have, err := q.shape()
		if err != nil {
			return err
		}
		if want.pageSize != have.pageSize {
			return fmt.Errorf("a page has %d bytes here and %d in the other database", have.pageSize, want.pageSize)
		}
		for pgno := have.pages + 1; pgno <= want.pages; pgno++ {
			set.add(pgno)
		}
		return patch(q, want.pages, func(put func(uint32, []byte) error) error {
			return set.each(want.pages, func(pgno uint32) error {
				if want.empty(pgno) {
					return nil
				}
				data, err := from.rawPage(pgno, want.pageSize)
				if err != nil {
					return err
				}
				if pgno <= have.pages {
					if now, err := q.rawPage(pgno, want.pageSize); err != nil || samePage(pgno, now, data) {
						return err
					}
				}
				return put(pgno, data)
			})
		})
	})
}

// sound refuses a database that is damaged inside.
func (q *conn) sound() error {
	var found string
	if _, err := q.get(`PRAGMA quick_check(1)`, nil, &found); err != nil {
		return err
	} else if found != "ok" {
		return fmt.Errorf("the database is damaged: %s", found)
	}
	return nil
}

// work is a copy of the database in which the writer finds out what a
// transaction changes. Only it sees the copy, which can be lost without harm.
type work struct {
	path string
	db   *sql.DB
	q    *conn // runs the jobs
	raw  *conn // only for patch
	at   walPos
}

// openWork copies the database. Nobody may write to it meanwhile. A checkpoint
// does no harm, since the log keeps all that it moves.
func (s *Store) openWork() (_ *work, err error) {
	if err := s.checkpoint(s.sh.look, "TRUNCATE"); err != nil && !isBusy(err) {
		return nil, err
	}
	f, err := os.CreateTemp(s.dir, workPrefix+"*.db")
	if err != nil {
		return nil, err
	}
	w := &work{path: f.Name()}
	defer func() {
		if err != nil {
			err = errors.Join(err, w.close())
		}
	}()
	if err := errors.Join(f.Close(), os.Remove(w.path)); err != nil {
		return nil, err
	}
	name := filepath.Join(s.dir, databaseFile)
	if err := quickCopy(name, w.path); err != nil {
		return nil, err
	}
	if err := quickCopy(name+"-wal", w.path+"-wal"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if w.db, err = sql.Open("sqlite", poolURL(w.path)+"&_pragma=synchronous(OFF)"); err != nil {
		return nil, err
	}
	if w.q, err = connectTo(w.db, -64<<10); err != nil {
		return nil, err
	}
	if w.raw, err = connectTo(w.db, -2<<10); err != nil {
		return nil, err
	}
	if err := w.q.exec("PRAGMA journal_mode = WAL"); err != nil {
		return nil, err
	}
	if at, err := w.q.place(); err != nil {
		return nil, err
	} else if at != s.sh.at {
		return nil, fmt.Errorf("the working copy has change %d of the database and not %d", at.seq, s.sh.at.seq)
	}
	w.changed()
	return w, nil
}

func quickCopy(from, to string) error {
	if clone(from, to) == nil {
		return nil
	}
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

func (w *work) close() error {
	var err error
	for _, q := range []*conn{w.q, w.raw} {
		if q != nil {
			err = errors.Join(err, q.close())
		}
	}
	if w.db != nil {
		err = errors.Join(err, w.db.Close())
	}
	return errors.Join(err, removeAll(w.path, w.path+"-wal", w.path+"-shm"))
}

// changed returns the pages that were written since it was last asked, and at
// times more.
func (w *work) changed() pageSet {
	var set pageSet
	at, err := scanLog(w.path+"-wal", w.at, set.add)
	if err != nil {
		set = pageSet{all: true}
	}
	w.at = at
	return set
}

// dump writes one state of the database into a new file, while others go on.
func (s *Store) dump(ctx context.Context, name string) (snap sharedlog.Snapshot, err error) {
	q, err := s.connect(-2 << 10)
	if err != nil {
		return snap, err
	}
	defer q.close()
	err = q.snapshot(func() error {
		at, err := q.place()
		if err != nil {
			return err
		}
		is, err := q.shape()
		if err != nil {
			return err
		}
		snap = sharedlog.Snapshot{Seq: at.seq, PageSize: is.pageSize, Pages: is.pages, Time: s.clock().UTC()}
		if _, err := q.get(`PRAGMA user_version`, nil, &snap.Schema); err != nil {
			return err
		}
		f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		out := bufio.NewWriterSize(f, 1<<20)
		all := pageSet{all: true}
		err = all.each(is.pages, func(pgno uint32) error {
			data := make([]byte, is.pageSize)
			if !is.empty(pgno) {
				var err error
				if data, err = q.rawPage(pgno, is.pageSize); err != nil {
					return err
				}
			}
			_, err := out.Write(data)
			return errors.Join(err, ctx.Err())
		})
		return errors.Join(err, out.Flush(), f.Close())
	})
	return snap, err
}
