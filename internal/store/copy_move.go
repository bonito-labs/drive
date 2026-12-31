package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

const (
	followFile = "follow.json"
	freezeLife = 2 * time.Minute
)

// MovedTo is where a server went.
type MovedTo struct {
	URL         string `json:"url"`
	Fingerprint string `json:"fingerprint,omitempty"`
}

// The rows of meta that stop a server from writing.
type movedRow struct {
	MovedTo
	ID    string    `json:"id"`
	Until time.Time `json:"until,omitzero"` // of a freeze
}

// MovedError is what a folder answers once its server has moved.
type MovedError struct{ To MovedTo }

func (e *MovedError) Error() string { return e.Unwrap().Error() }

func (e *MovedError) Unwrap() error {
	err := api.Errorf(api.CodeUnavailable, "This server has moved to %s. Use it there.", e.To.URL)
	err.Moving = true
	return err
}

// UnfinishedMoveError is a folder that a move froze and did not finish.
// UndoMove lifts that: the other server was never told to lead.
type UnfinishedMoveError struct{ To MovedTo }

func (e *UnfinishedMoveError) Error() string { return e.Unwrap().Error() }

func (e *UnfinishedMoveError) Unwrap() error {
	return api.Errorf(api.CodeUnavailable, "A move of this server to %s did not finish. To go on here, run bonito move --undo.", e.To.URL)
}

// FollowerError is a folder that holds a copy and does not lead.
type FollowerError struct{ Dir string }

func (e *FollowerError) Error() string { return e.Unwrap().Error() }

func (e *FollowerError) Unwrap() error {
	return api.Errorf(api.CodeUnavailable, "This server holds a copy of another one and serves nobody. To put it in charge, run bonito follow --take-over.")
}

var errMoving = &api.Error{Code: api.CodeUnavailable, Message: "This server is moving to a new address. Try again in a moment.", Moving: true}

func follows(dir string) error {
	_, err := os.Stat(filepath.Join(dir, followFile))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	}
	return &FollowerError{dir}
}

func (q *conn) stopped() (moved, freeze *movedRow, err error) {
	err = q.each(`SELECT key, value FROM meta WHERE key IN ('freeze', 'moved')`, nil, func(rows *sql.Rows) (bool, error) {
		var key string
		var value []byte
		if err := rows.Scan(&key, &value); err != nil {
			return false, err
		}
		row := &movedRow{}
		if err := json.Unmarshal(value, row); err != nil {
			return false, fmt.Errorf("meta %s: %w", key, err)
		}
		if key == "moved" {
			moved = row
		} else {
			freeze = row
		}
		return true, nil
	})
	return moved, freeze, err
}

// gate is asked in every write transaction, of every process. refuse is why
// none but the move's own writes may happen.
func (s *Store) gate(q *conn) (refuse, err error) {
	moved, freeze, err := q.stopped()
	switch {
	case err != nil:
		return nil, err
	case moved != nil:
		return &MovedError{moved.MovedTo}, nil
	case freeze == nil:
		return nil, nil
	case s.now().After(freeze.Until):
		return nil, q.exec(`DELETE FROM meta WHERE key = 'freeze'`)
	}
	return errMoving, nil
}

// refuseStopped keeps a folder that must not lead from being opened.
func refuseStopped(q *conn) error {
	var one int
	if found, err := q.get(`SELECT 1 FROM sqlite_schema WHERE name = 'meta'`, nil, &one); err != nil || !found {
		return err
	}
	moved, freeze, err := q.stopped()
	switch {
	case err != nil:
		return err
	case moved != nil:
		return &MovedError{moved.MovedTo}
	case freeze != nil:
		return &UnfinishedMoveError{freeze.MovedTo}
	}
	return nil
}

func refuseMoved(q *conn) error {
	moved, _, err := q.stopped()
	if err == nil && moved != nil {
		err = &MovedError{moved.MovedTo}
	}
	return err
}

// Moved says where this server went, or nil when it did not.
func (s *Store) Moved(ctx context.Context) (*MovedTo, error) {
	var to *MovedTo
	err := s.read(ctx, func(q *conn) error {
		moved, _, err := q.stopped()
		if moved != nil {
			to = &moved.MovedTo
		}
		return err
	})
	return to, err
}

func (s *Store) movedRow(ctx context.Context) (moved *movedRow, err error) {
	err = s.read(ctx, func(q *conn) error {
		moved, _, err = q.stopped()
		return err
	})
	return moved, err
}

// stoppedFolder opens the database of a folder that no server has open.
func stoppedFolder(ctx context.Context, dir string, fn func(q *conn) error) error {
	if err := follows(dir); err != nil {
		return err
	}
	name := filepath.Join(dir, databaseFile)
	if _, err := os.Stat(name); err != nil {
		return fmt.Errorf("there is no Bonito data in %s", dir)
	}
	lock, err := lockFile(filepath.Join(dir, "lock"))
	if err != nil {
		return lockError(err, dir)
	}
	defer lock.Close()
	return onDatabase(ctx, databaseURL(name), fn)
}

// onDatabase runs fn on one connection to a database that nothing else has open.
func onDatabase(ctx context.Context, url string, fn func(q *conn) error) error {
	db, err := sql.Open("sqlite", url)
	if err != nil {
		return err
	}
	c, err := db.Conn(ctx)
	if err != nil {
		return errors.Join(err, db.Close())
	}
	q := &conn{c: c, stmts: map[string]*sql.Stmt{}, forks: map[int64]fork{}}
	closed := false
	defer func() {
		if !closed { // fn panicked
			q.close()
			db.Close()
		}
	}()
	err = fn(q)
	closed = true
	return errors.Join(err, q.close(), db.Close())
}

func (q *conn) close() error {
	var errs []error
	for _, stmt := range q.stmts {
		errs = append(errs, stmt.Close())
	}
	errs = append(errs, q.c.Close())
	if q.view != nil {
		errs = append(errs, q.view.leave())
	}
	return errors.Join(errs...)
}

// UndoMove lets a folder lead again after a move, finished or not. After a
// finished one, only when the other server is off: two that lead lose edits.
func UndoMove(ctx context.Context, dir string) error {
	return stoppedFolder(ctx, dir, func(q *conn) error {
		var one int
		if found, err := q.get(`SELECT 1 FROM meta WHERE key IN ('freeze', 'moved')`, nil, &one); err != nil {
			return err
		} else if !found {
			return errors.New("this server has not moved")
		}
		return q.exec(`DELETE FROM meta WHERE key IN ('freeze', 'moved') OR key LIKE 'came:%'`)
	})
}

// FinishMove tells the new server to lead, for an old one that was restarted
// between its last round and the answer. It can be called until it succeeds.
func FinishMove(ctx context.Context, dir string, to io.ReadWriteCloser) error {
	return stoppedFolder(ctx, dir, func(q *conn) error {
		moved, _, err := q.stopped()
		if err != nil {
			return err
		}
		if moved == nil {
			return errors.New("this server has not moved")
		}
		w := newWire(to, copyTimeout)
		defer context.AfterFunc(ctx, func() { to.Close() })()
		var h hello
		if err := w.expect(mHello, &h); err != nil {
			return err
		}
		if h.Led == moved.ID {
			return nil
		}
		if err := welcome(w, roundHead{Schema: len(migrations), Epoch: h.Epoch, Count: h.Count}); err != nil {
			return err
		}
		return tellToLead(w, moved.ID)
	})
}

func tellToLead(w *wire, id string) error {
	if err := w.say(mLead, leadOrder{id}); err != nil {
		return err
	}
	return w.expect(mLeading, nil)
}

// ConfirmLead answers an old server that did not hear that this one leads since
// their move.
func (s *Store) ConfirmLead(ctx context.Context, conn io.ReadWriteCloser) error {
	led, err := s.Setting(ctx, "led")
	if err != nil {
		return err
	}
	if led == "" {
		return errors.New("this server was not moved here")
	}
	return newWire(conn, copyTimeout).say(mHello, hello{Proto: copyProtocol, Schema: len(migrations), Epoch: s.epoch, Led: led})
}
