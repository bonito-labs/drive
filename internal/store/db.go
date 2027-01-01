// Package store keeps drives on disk: metadata in SQLite, large blocks in
// files or a bucket. It decides who may do what, inside the same transaction
// that reads or changes the data.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bonito-labs/drive/internal/search"
	"github.com/bonito-labs/drive/internal/sharedlog"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/bonito-labs/drive/internal/api"
)

// Options changes how a data folder is used. The zero value is fine.
type Options struct {
	// Bucket is where large blocks go, as OpenBucket takes it. The data
	// remembers it. Without one they are files in the data folder.
	Bucket string
	// Shared is the log of a database that several computers share. Large
	// blocks are then in its bucket.
	Shared  sharedlog.Shared
	Getenv  func(string) string // finds the keys of the bucket; os.Getenv if nil
	Name    string
	Version string
	Now     func() time.Time
	Log     *slog.Logger
	// Stopped opens a folder whose server has moved, to say so. Nothing but
	// what copying and moving need can be written there.
	Stopped bool

	// For tests of shared data.
	step       func(name string) error
	trustClock bool // it may jump
	tables     int  // the version of the tables that it knows, if not the newest
}

// Store is one open data folder.
type Store struct {
	dir     string
	opt     Options
	blobs   Blobs
	log     *slog.Logger
	now     func() time.Time
	lock    *os.File
	db      *sql.DB
	readers chan struct{} // one for each of idle
	idleMu  sync.Mutex
	idle    []*conn // the last used at the end
	opened  int     // readers
	jobs    chan *job
	closing chan struct{}
	drained chan struct{} // closed when the writer has ended
	stopped sync.WaitGroup
	once    sync.Once
	hub     hub
	stripes [256]sync.Mutex // by first byte of a block hash: writing and deleting one block never overlap
	used    lastUsed
	spare   spare
	made    madeFiles
	written atomic.Bool // since the last checkpoint
	epoch   string
	index   *search.Index
	track   tracker
	copies  sync.WaitGroup
	copyMu  sync.Mutex
	copying int // running copies

	linking    sync.Mutex   // LinkBucket
	moving     atomic.Bool  // includes counting local files and the final rescan
	leftBlocks atomic.Int64 // on the disk, and yet to go to the bucket
	leftBytes  atomic.Int64
	damaged    atomic.Int64 // that stay on the disk
	// bucketProblem is what was wrong with the bucket of this server the last time, or nil.
	bucketProblem atomic.Pointer[string]

	attached bool    // a server may be writing as well
	sh       *shared // nil when no other computer has this data
}

const (
	databaseFile = "bonito.db"
	readerCount  = 16
	maxBatch     = 256
	batchTime    = 20 * time.Millisecond
)

// lockWait is for a server that was killed. It no longer answers, and holds its
// files a little longer.
var lockWait = 5 * time.Second

// Open opens a data folder, making or upgrading it when needed. Only one
// process can have it open.
func Open(dir string, opt Options) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("cannot use %s for data: %w", dir, err)
	}
	return opening(dir, func() (*Store, error) { return openLocked(dir, opt) })
}

func openLocked(dir string, opt Options) (*Store, error) {
	if err := follows(dir); err != nil {
		return nil, err
	}
	lock, err := lockFile(filepath.Join(dir, "lock"))
	for end := time.Now().Add(lockWait); lockBusy(err) && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
		lock, err = lockFile(filepath.Join(dir, "lock"))
	}
	if err != nil {
		if !lockBusy(err) {
			return nil, fmt.Errorf("cannot use %s for data: %w", dir, err)
		}
		return nil, fmt.Errorf("another Bonito server is already using %s", dir)
	}
	s := newStore(dir, opt)
	s.lock = lock
	if err := s.start(false); err != nil {
		return nil, errors.Join(err, s.release())
	}
	if err := s.openShared(); err != nil {
		return nil, errors.Join(err, s.Close())
	}
	return s, nil
}

func newStore(dir string, opt Options) *Store {
	s := &Store{
		dir: dir, opt: opt, log: opt.Log, now: opt.Now,
		jobs: make(chan *job, maxBatch), closing: make(chan struct{}), drained: make(chan struct{}),
	}
	s.hub.init()
	s.used.seen, s.used.first = map[string]bool{}, make(chan struct{}, 1)
	if s.log == nil {
		s.log = slog.Default()
	}
	if s.now == nil {
		s.now = time.Now
	}
	return s
}

// start opens the parts. An attached store leaves to the server what only one
// process may do.
func (s *Store) start(attached bool) (err error) {
	s.attached = attached
	if err := follows(s.dir); err != nil {
		return err
	}
	if err := s.prepareShared(attached); err != nil {
		return err
	}
	if err := private(filepath.Join(s.dir, databaseFile)); err != nil {
		return fmt.Errorf("cannot open the database in %s: %w", s.dir, err)
	}
	if s.db, err = sql.Open("sqlite", poolURL(filepath.Join(s.dir, databaseFile))); err != nil {
		return err
	}
	s.db.SetMaxOpenConns(readerCount + 5 + maxCopies)
	s.db.SetMaxIdleConns(readerCount + 3)
	writer, err := s.connect(-64 << 10)
	if err != nil {
		return fmt.Errorf("cannot open the database in %s: %w", s.dir, err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, writer.close())
		}
	}()
	if err := refuseStopped(writer); err != nil && !s.opt.Stopped {
		return err
	}
	if err := s.knowShared(writer); err != nil {
		return err
	}
	if attached {
		err = current(writer, s.tables())
	} else if s.sh != nil {
		err = notNewer(writer) // openShared upgrades it
	} else {
		// Choose incremental vacuum before creating the first page.
		// Setting it again writes the header even on a refused database.
		var pages int
		if _, err := writer.get("PRAGMA page_count", nil, &pages); err != nil {
			return err
		}
		if pages == 0 {
			if err := writer.exec("PRAGMA auto_vacuum = INCREMENTAL"); err != nil {
				return err
			}
		}
		err = migrate(writer)
	}
	if err != nil {
		return err
	}
	// Changing the journal mode also writes the header. Accept the data first.
	if err := writer.exec("PRAGMA journal_mode = WAL"); err != nil {
		return err
	}
	if _, err := writer.get(`SELECT value FROM meta WHERE key = 'epoch'`, nil, &s.epoch); err != nil {
		return err
	}
	if s.blobs == nil {
		if s.blobs, err = s.openBlobs(writer, attached); err != nil {
			return err
		}
	}
	if !attached {
		if s.index, err = search.Open(filepath.Join(s.dir, "index")); err != nil {
			return fmt.Errorf("cannot open the search index in %s: %w", s.dir, err)
		}
	}
	s.readers = make(chan struct{}, readerCount)
	for range readerCount {
		reader, err := s.connect(-8 << 10)
		if err != nil {
			return err
		}
		if err := reader.exec("PRAGMA query_only = 1"); err != nil {
			return errors.Join(err, reader.close())
		}
		s.putReader(reader)
		s.opened++
	}
	// Finish opening connections before handing the writer to its goroutine.
	var log *conn
	if !attached {
		if log, err = s.connect(-1 << 10); err != nil {
			return err
		}
	}
	if s.sh != nil {
		if s.sh.look, err = s.connect(-8 << 10); err != nil {
			return err
		}
		if !noSync { // the log in the storage has what a power cut takes
			if err := writer.exec("PRAGMA synchronous = NORMAL"); err != nil {
				return errors.Join(err, s.sh.look.close())
			}
		}
		s.sh.main = writer
	}
	s.stopped.Go(func() {
		defer close(s.drained)
		if s.sh != nil {
			s.sharedWriter()
			return
		}
		defer writer.close()
		s.writer(writer)
	})
	if log != nil {
		s.stopped.Go(func() {
			defer log.close()
			s.checkpointer(log)
		})
		if s.sh != nil {
			s.stopped.Go(s.keepReserve)
			s.stopped.Go(s.poller)
			s.stopped.Go(s.snapshotter)
			s.stopped.Go(s.compactor)
			s.stopped.Go(s.cleaner)
		} else if !s.opt.Stopped {
			s.stopped.Go(s.keepReserve)
			s.stopped.Go(s.saveLastUsed)
			s.stopped.Go(s.cleaner)
			if disk, ok := s.blobs.(*Disk); ok && disk.next.Load() != nil {
				s.startMoving(disk)
			}
		}
	}
	return nil
}

// private keeps others on this computer from reading the database, also in a
// folder that they can open. The files beside it get the same mode.
func private(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	if err := errors.Join(f.Chmod(0o600), f.Close()); err != nil && runtime.GOOS != "windows" {
		return err
	}
	return nil
}

// databaseURL opens an existing database outside a Store.
func databaseURL(path string) string {
	return poolURL(path) + "&_pragma=journal_mode(WAL)"
}

// poolURL asks for full durability: a commit returns after the log is on
// the disk itself, which on macOS needs fullfsync. The writer sets WAL once.
func poolURL(path string) string {
	path = filepath.ToSlash(path)
	if !strings.HasPrefix(path, "/") {
		if abs, err := filepath.Abs(path); err == nil {
			path = filepath.ToSlash(abs)
		}
	}
	if runtime.GOOS == "windows" {
		path = "/" + path
	}
	pragmas := url.Values{"_pragma": {
		"busy_timeout(10000)", "synchronous(FULL)", "fullfsync(1)", "checkpoint_fullfsync(1)",
		"temp_store(MEMORY)", "journal_size_limit(67108864)", "wal_autocheckpoint(16384)",
	}}
	if noSync {
		pragmas.Add("_pragma", "synchronous(OFF)")
	}
	return "file://" + (&url.URL{Path: path}).EscapedPath() + "?" + pragmas.Encode()
}

// Close finishes the writes already accepted and releases the folder.
func (s *Store) Close() error {
	err := error(nil)
	s.once.Do(func() {
		s.copyMu.Lock()
		close(s.closing)
		s.copyMu.Unlock()
		s.copies.Wait()
		s.stopped.Wait()
		err = s.release()
	})
	return err
}

func (s *Store) release() error {
	var err error
	if s.sh != nil {
		s.sh.cancel()
	}
	if s.index != nil {
		err = s.index.Close() // it may still be reading blocks
	}
	if s.db != nil {
		// The last connection that ends puts the log into the database.
		late := time.After(5 * time.Second)
		for ; s.opened > 0; s.opened-- {
			select {
			case <-s.readers:
				err = errors.Join(err, s.takeReader(false).close())
				continue
			case <-late: // someone still reads
			}
			break
		}
		err = errors.Join(err, s.db.Close())
	}
	if s.sh != nil {
		if v := s.sh.view.Swap(nil); v != nil {
			err = errors.Join(err, v.leave())
		}
	}
	if s.lock != nil {
		err = errors.Join(err, unlock(s.lock))
	}
	return err
}

// conn is one connection with its prepared statements. One goroutine uses it at a time.
type conn struct {
	c     *sql.Conn
	stmts map[string]*sql.Stmt
	forks map[int64]fork
	view  *view // that it reads, or nil
}

func (s *Store) connect(cache int) (*conn, error) { return connectTo(s.db, cache) }

func connectTo(db *sql.DB, cache int) (*conn, error) {
	c, err := db.Conn(context.Background())
	if err != nil {
		return nil, err
	}
	q := &conn{c: c, stmts: map[string]*sql.Stmt{}, forks: map[int64]fork{}}
	if err := q.exec(fmt.Sprintf("PRAGMA cache_size = %d", cache)); err != nil {
		return nil, errors.Join(err, q.close())
	}
	return q, nil
}

func (q *conn) stmt(text string) (*sql.Stmt, error) {
	if stmt, ok := q.stmts[text]; ok {
		return stmt, nil
	}
	stmt, err := q.c.PrepareContext(context.Background(), text)
	if err != nil {
		return nil, fmt.Errorf("%w in %s", err, text)
	}
	q.stmts[text] = stmt
	return stmt, nil
}

func (q *conn) exec(text string, args ...any) error {
	_, err := q.run(text, args...)
	return err
}

// run executes a statement and returns how many rows it changed.
func (q *conn) run(text string, args ...any) (int64, error) {
	stmt, err := q.stmt(text)
	if err != nil {
		return 0, err
	}
	result, err := stmt.Exec(args...)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// each calls fn for every row. fn returns false to stop.
func (q *conn) each(text string, args []any, fn func(rows *sql.Rows) (bool, error)) error {
	stmt, err := q.stmt(text)
	if err != nil {
		return err
	}
	rows, err := stmt.Query(args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if more, err := fn(rows); err != nil || !more {
			return err
		}
	}
	return rows.Err()
}

// get reads one row and reports whether there was one.
func (q *conn) get(text string, args []any, dest ...any) (bool, error) {
	stmt, err := q.stmt(text)
	if err != nil {
		return false, err
	}
	err = stmt.QueryRow(args...).Scan(dest...)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// apart runs fn on one consistent snapshot like read, for work that goes through
// the whole database: on a connection and with a cache of its own.
func (s *Store) apart(fn func(q *conn) error) error {
	q, err := s.reader(-256 << 10)
	if err != nil {
		return err
	}
	defer q.close()
	defer q.exec("PRAGMA cache_size = -2000") // the pool may use the connection again
	if err := q.exec("BEGIN"); err != nil {
		return err
	}
	defer q.exec("ROLLBACK")
	return fn(q)
}

// read runs fn on one consistent snapshot. It never waits for writers.
func (s *Store) read(ctx context.Context, fn func(q *conn) error) error {
	return s.catchingUp(ctx, func() error { return s.readOnce(ctx, fn) })
}

// takeReader may be called after a receive from s.readers. Each reader fills a
// cache of its own, so reads take the one used last.
func (s *Store) takeReader(oldest bool) *conn {
	s.idleMu.Lock()
	defer s.idleMu.Unlock()
	i := len(s.idle) - 1
	if oldest {
		i = 0
	}
	q := s.idle[i]
	s.idle = slices.Delete(s.idle, i, i+1)
	return q
}

func (s *Store) putReader(q *conn) {
	s.idleMu.Lock()
	s.idle = append(s.idle, q)
	s.idleMu.Unlock()
	s.readers <- struct{}{}
}

func (s *Store) readOnce(ctx context.Context, fn func(q *conn) error) error {
	var q *conn
	select {
	case <-s.readers:
		q = s.takeReader(false)
	case <-ctx.Done():
		return ctx.Err()
	case <-s.closing:
		return closed()
	}
	defer func() { s.putReader(q) }()
	next, err := s.renew(q)
	q = next
	if err != nil {
		return s.fault(err)
	}
	if err := q.exec("BEGIN"); err != nil {
		return s.fault(err)
	}
	defer q.exec("ROLLBACK")
	return s.fault(fn(q))
}

type job struct {
	ctx     context.Context // checked before retrying a split batch
	run     func(t *txn) error
	control bool // runs also while a move keeps others from writing
	upgrade bool // only changes the tables of shared data
	again   bool // the disk was full, and may have some room now
	tries   int
	err     error
	done    chan struct{}
}

// txn is a write transaction shared by every job of a batch.
type txn struct {
	*conn
	after []func()
}

// onCommit runs fn once the change is durable.
func (t *txn) onCommit(fn func()) { t.after = append(t.after, fn) }

// write runs fn in a transaction and returns once it is durable. Jobs that
// arrive together share one fsync, and one that fails leaves the others alone.
func (s *Store) write(ctx context.Context, fn func(t *txn) error) error {
	write := func() error { return s.catchingUp(ctx, func() error { return s.queue(ctx, job{run: fn}) }) }
	if b := s.shared(); b != nil {
		return b.bringing(ctx, write)
	}
	return write()
}

// control is write for what copying and moving need.
func (s *Store) control(ctx context.Context, fn func(t *txn) error) error {
	return s.queue(ctx, job{run: fn, control: true})
}

func (s *Store) queue(ctx context.Context, want job) error {
	want.ctx = ctx
	for {
		j := want
		j.done = make(chan struct{})
		if err := s.wait(ctx, &j); !j.again {
			return err
		}
		want.tries++
	}
}

func (s *Store) wait(ctx context.Context, j *job) error {
	select {
	case <-s.closing:
		return closed()
	default:
	}
	select {
	case s.jobs <- j:
	case <-ctx.Done():
		return ctx.Err()
	case <-s.closing:
		return closed()
	}
	select {
	case <-j.done:
	case <-s.closing:
		<-s.drained // not s.stopped, which also waits for goroutines that write
		select {
		case <-j.done:
		default:
			return closed()
		}
	}
	return j.err
}

func closed() error {
	return api.Errorf(api.CodeUnavailable, "The server is stopping. Try again in a moment.")
}

func (s *Store) writer(q *conn) {
	for {
		select {
		case j := <-s.jobs:
			s.batch(q, j)
		case <-s.closing:
			for {
				select {
				case j := <-s.jobs:
					s.batch(q, j)
				default:
					return
				}
			}
		}
	}
}

// checkpointer moves what is in the log into the database, so that commits do
// not stop to do it. They do when it falls 64 MiB behind.
func (s *Store) checkpointer(q *conn) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
		case <-s.closing:
			return
		}
		if s.written.Swap(false) {
			if err := s.checkpoint(q, "PASSIVE"); err != nil {
				s.log.Error("a checkpoint of the database failed", "error", err)
			}
		}
	}
}

func (s *Store) checkpoint(q *conn, mode string) error {
	return q.each(`PRAGMA wal_checkpoint(`+mode+`)`, nil, func(*sql.Rows) (bool, error) { return true, nil })
}

// begin waits for the lock of the database. SQLite looks only every 100 ms, and
// a busy server gives it up for less than a millisecond between two writes.
func (s *Store) begin(q *conn) error {
	if !s.attached {
		return q.exec("BEGIN IMMEDIATE")
	}
	if err := q.exec("PRAGMA busy_timeout = 0"); err != nil {
		return err
	}
	defer q.exec("PRAGMA busy_timeout = 10000")
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(200 * time.Microsecond) {
		if err := q.exec("BEGIN IMMEDIATE"); !isBusy(err) || time.Now().After(end) {
			return err
		}
	}
}

func isBusy(err error) bool {
	var broken *sqlite.Error
	return errors.As(err, &broken) && slices.Contains([]int{sqlite3.SQLITE_BUSY, sqlite3.SQLITE_LOCKED, sqlite3.SQLITE_PROTOCOL}, broken.Code()&0xff)
}

func (s *Store) batch(q *conn, first *job) {
	t, jobs, start := &txn{conn: q}, []*job{first}, time.Now()
	var refuse error
	wrote := false
	begin := func() error {
		err := s.begin(q)
		if err == nil {
			refuse, err = s.gate(q)
		}
		if err == nil {
			err = s.track.before(q)
		}
		return err
	}
	err, begun := begin(), true
	for i := 0; err == nil && i < len(jobs); i++ {
		if !begun {
			if err = begin(); err != nil {
				break
			}
			begun = true
		}
		if refuse != nil && !jobs[i].control {
			jobs[i].err = refuse
		} else if i == 0 {
			// Nothing else is in the transaction yet. A savepoint would copy
			// every page that a large commit changes.
			if s.try(t, jobs[i]) != nil {
				q.exec("ROLLBACK") // SQLite may have done it
				begun = false
			}
		} else if err = s.step(t, jobs[i]); err != nil {
			break
		}
		if len(jobs) < maxBatch && time.Since(start) < batchTime {
			select {
			case j := <-s.jobs:
				jobs = append(jobs, j)
			default:
			}
		}
	}
	if err == nil && begun {
		wrote, err = s.track.count(q)
	}
	finished := err == nil && begun
	if finished {
		err = q.exec("COMMIT")
	}
	if err != nil {
		q.exec("ROLLBACK")
		clear(q.forks)
		s.track.lose()
		full := outOfSpace(err) // then the end of it is not in the log
		if err = s.fault(err); finished && !full {
			// Whether it is in the log shows only when that is read again.
			err = api.Errorf(api.CodeUnavailable, "The server could not finish saving this. Try again, and check the server's disk.")
		}
	} else {
		if wrote {
			s.track.after(filepath.Join(s.dir, databaseFile))
		}
		s.written.Store(true)
		for _, fn := range t.after {
			fn()
		}
	}
	full, fresh := false, true
	for _, j := range jobs {
		if err != nil && j.err == nil {
			j.err = err
		}
		if isDiskFull(j.err) {
			full, fresh = true, fresh && j.tries == 0
		}
	}
	// A log that is all in the database begins again from its start.
	if full && (s.checkpoint(q, "FULL") != nil || !fresh) {
		full = giveRoom(s.dir)
	}
	for _, j := range jobs {
		j.again = full && isDiskFull(j.err)
		close(j.done)
	}
}

// step runs one job. It returns an error only when the whole batch is lost.
func (s *Store) step(t *txn, j *job) error {
	if err := t.exec("SAVEPOINT job"); err != nil {
		return err
	}
	if err := s.try(t, j); err != nil {
		if undo := t.exec("ROLLBACK TO job"); undo != nil {
			if outOfSpace(err) { // SQLite may have taken back the whole batch
				return err
			}
			return undo
		}
	}
	return t.exec("RELEASE job")
}

// try runs a job, whose writes have to be taken back when it fails.
func (s *Store) try(t *txn, j *job) error {
	after := len(t.after)
	err := protect(func() error { return j.run(t) })
	if err != nil {
		j.err = s.fault(err)
		t.after = t.after[:after]
		clear(t.forks)
	}
	return err
}

func protect(fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v\n%s", r, debug.Stack())
		}
	}()
	return fn()
}

// fault turns anything that is not a refusal into one that is safe to show.
func (s *Store) fault(err error) error {
	var refusal *api.Error
	var need *needMerge
	var far needBlocks
	var late behind
	var broken *sqlite.Error
	switch {
	case err == nil, errors.As(err, &refusal), errors.As(err, &need), errors.As(err, &far), errors.As(err, &late), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	case outOfSpace(err):
		return api.Errorf(api.CodeFull, "%s", diskFull)
	case errors.Is(err, errBucket):
		s.log.Error("the bucket failed", "error", err)
		if s.sh != nil {
			return api.Errorf(api.CodeUnavailable, "The shared storage cannot be used now, so large files cannot be saved, nor opened if they are not on this computer. bonito cloud status says what is wrong.")
		}
		return api.Errorf(api.CodeUnavailable, "The server cannot use its bucket right now. Try again in a moment. Its log says more.")
	case isBusy(err):
		s.log.Warn("another program kept the database locked", "error", err)
		return api.Errorf(api.CodeUnavailable, "The server is busy, as another program is using its data. Nothing was changed. Try again in a moment.")
	case errors.As(err, &broken) && broken.Code()&0xff == sqlite3.SQLITE_IOERR:
		s.log.Error("storage failed", "error", err)
		return api.Errorf(api.CodeUnavailable, "The server could not write to its disk. Nothing was changed. Try again, and check the server's disk.")
	}
	s.log.Error("store failed", "error", err)
	return api.Errorf(api.CodeInternal, "Something went wrong on the server. Nothing was changed. Its log says what.")
}
