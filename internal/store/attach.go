package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/bonito-labs/drive/internal/api"
)

// purgeAfter is how long a deleted drive can be brought back.
const purgeAfter = 30 * 24 * time.Hour

// Attach opens a data folder that a server may be running on, to look after it.
// It has no search, cleans nothing up and does not upgrade the data.
func Attach(dir string, opt Options) (*Store, error) {
	if _, err := os.Stat(filepath.Join(dir, databaseFile)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("there is no Bonito data in %s", dir)
		}
		return nil, err
	}
	return opening(dir, func() (*Store, error) {
		s := newStore(dir, opt)
		if err := s.start(true); err != nil {
			return nil, errors.Join(err, s.release())
		}
		return s, nil
	})
}

// The server publishes its certificate last, once its key is in place.
var beside = []string{"name", "tls.key", "tls.crt"}

func copyBeside(from, to string) error {
	for _, name := range beside {
		if err := copyFile(filepath.Join(from, name), filepath.Join(to, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.CreateTemp(filepath.Dir(to), filepath.Base(to)+".*") // readable only by its owner
	if err != nil {
		return err
	}
	defer os.Remove(out.Name())
	_, err = io.Copy(out, in)
	if err == nil {
		err = flush(out)
	}
	if err := errors.Join(err, out.Close()); err != nil {
		return err
	}
	return os.Rename(out.Name(), to)
}

// renew gives a copy of a database an epoch of its own, since clients must
// notice that seqs and revs may mean something else in it, and a bucket of its
// own, since two servers on one would delete each other's blocks. It is not
// shared with the network until someone says so.
func renew(ctx context.Context, name, bucket, id string) error {
	db, err := sql.Open("sqlite", databaseURL(name))
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, discardBrowserSetup+`
		UPDATE meta SET value = lower(hex(randomblob(8))) WHERE key = 'epoch';
		DELETE FROM meta WHERE key IN ('bucket', 'bucket_id', 'share', 'freeze', 'led', 'shared', 'round');`); err != nil {
		return err
	}
	if bucket != "" {
		if _, err := db.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES ('bucket', ?), ('bucket_id', ?)`, bucket, id); err != nil {
			return err
		}
	}
	if _, err := db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return err
	}
	return db.Close()
}

// RestoreOptions says how to fill a new data folder.
type RestoreOptions struct {
	Options      // for a bucket
	Damaged bool // go on without the blocks that are missing or damaged
	// Apart takes a folder that shares its data with other computers, and what
	// is in it of the large blocks, and shares nothing.
	Apart bool
	End   Ending
}

// Ending says which of the access that a backup brings back is ended.
type Ending int

const (
	EndNothing Ending = iota
	EndTokens         // the tokens of agents and sandboxes, and every link
	EndAll            // also every sign-in and invitation
)

func backupFile(from string) (fs.FileInfo, error) {
	info, err := os.Stat(filepath.Join(from, databaseFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("there is no backup in %s", from)
	} else if err != nil {
		return nil, fmt.Errorf("cannot read the backup: %w", err)
	}
	return info, nil
}

// BackupTime is when the database of a backup, or of a stopped server, was last written.
func BackupTime(from string) (time.Time, error) {
	info, err := backupFile(from)
	if err != nil {
		return time.Time{}, err
	}
	last := info.ModTime()
	if log, err := os.Stat(filepath.Join(from, databaseFile+"-wal")); err == nil && log.Size() > 0 && log.ModTime().After(last) {
		last = log.ModTime()
	}
	return last, nil
}

func end(q *conn, what Ending) error {
	var texts []string
	switch what {
	case EndTokens:
		const theirs = ` IN (SELECT id FROM tokens WHERE kind <> 'device')`
		texts = []string{`DELETE FROM shared`, `DELETE FROM grants WHERE token` + theirs, `DELETE FROM sessions WHERE token` + theirs,
			`DELETE FROM links WHERE token` + theirs, `DELETE FROM uploads WHERE holder` + theirs, `DELETE FROM held WHERE token` + theirs,
			`DELETE FROM tokens WHERE kind <> 'device'`}
	case EndAll:
		for _, table := range []string{"shared", "grants", "sessions", "links", "devices", "invites", "uploads", "held", "tokens"} {
			texts = append(texts, `DELETE FROM `+table)
		}
	default:
		return nil
	}
	texts = append(texts, `DELETE FROM holds WHERE id NOT IN (SELECT hold FROM held)`, `DELETE FROM held_files WHERE hold NOT IN (SELECT id FROM holds)`)
	for _, text := range texts {
		if err := q.exec(text); err != nil {
			return err
		}
	}
	return nil
}

// usable refuses a copy of a database that no server of this version could run
// on. Unless damage is accepted, it reads all of it.
func usable(ctx context.Context, name string, damaged bool) error {
	db, err := sql.Open("sqlite", databaseURL(name))
	if err != nil {
		return err
	}
	defer db.Close()
	var version int
	var found, more string
	err = db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version)
	if version > len(migrations) {
		return errors.New("this backup was made by a newer Bonito, so nothing was restored. Update Bonito on this machine, then restore it again")
	}
	if err == nil && version > 0 {
		if damaged {
			return nil
		}
		more = ", or add --damaged to restore what is left of this one"
		if err = db.QueryRowContext(ctx, `PRAGMA integrity_check(1)`).Scan(&found); found == "ok" {
			return nil
		}
	}
	var broken *sqlite.Error
	if err != nil && (!errors.As(err, &broken) || broken.Code()&0xff != sqlite3.SQLITE_CORRUPT && broken.Code()&0xff != sqlite3.SQLITE_NOTADB) {
		return err
	}
	return fmt.Errorf("the database in this backup is damaged, so nothing was restored. Restore another backup%s", more)
}

// Restore fills a new data folder from a backup, or from the folder of a server
// that is not running. Until the last step the new folder has no database, so
// that a restore which was cut short can be started again. It returns how many
// blocks the backup lacks.
func Restore(ctx context.Context, from, to string, opt RestoreOptions) (lost int, err error) {
	if _, err := backupFile(from); err != nil {
		return 0, err
	}
	if inside(to, from) || inside(from, to) {
		return 0, errors.New("choose a new folder for the server, away from the backup")
	}
	if err := os.MkdirAll(to, 0o700); err != nil {
		return 0, err
	}
	lock, err := lockFile(filepath.Join(to, "lock"))
	if err != nil {
		return 0, lockError(err, to)
	}
	defer lock.Close()
	if err := follows(to); err != nil {
		return 0, fmt.Errorf("%s holds a copy of a server. Choose a new folder", to)
	}
	sourceName := filepath.Join(from, "lock")
	source, err := lockFile(sourceName)
	if err != nil && readOnlyBackupLock(err) {
		// A server may still hold the lock even if we cannot write it.
		source, err = os.Open(sourceName)
		if errors.Is(err, fs.ErrNotExist) {
			err = nil // a read-only backup without a lock file
		} else if err == nil {
			err = lockShared(source)
		}
	}
	if source != nil {
		defer source.Close()
	}
	if err != nil {
		return 0, lockError(err, from)
	}

	stage, err := stageCopy(ctx, from, to, false)
	if err != nil {
		return 0, err
	}
	defer stage.discard()
	fresh := filepath.Join(stage.dir, databaseFile)
	if err := copyFile(filepath.Join(from, databaseFile), fresh); err != nil {
		return 0, err
	}
	if err := copyFile(filepath.Join(from, databaseFile+"-wal"), fresh+"-wal"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return 0, err
	}
	if err := usable(ctx, fresh, opt.Damaged); err != nil {
		return 0, err
	}
	// A server that moved away leads nowhere else.
	if err := onDatabase(ctx, databaseURL(fresh), func(q *conn) error { return errors.Join(refuseMoved(q), frozen(q)) }); err != nil {
		return 0, err
	}
	hashes, sent, bucket, err := largeBlocks(ctx, fresh)
	if err != nil {
		return 0, err
	}
	if bucket != "" && !opt.Apart {
		return 0, fmt.Errorf("the files of that server are in %s. Make a backup with bonito admin backup and restore that", bucket)
	}

	var blocks Blobs
	id := ""
	if opt.Bucket == "" {
		blocks, err = NewDisk(filepath.Join(to, "blocks"))
	} else {
		blocks, id, err = claimBucket(ctx, to, opt.Options)
	}
	if err != nil {
		return 0, err
	}
	disk, onDisk := blocks.(*Disk)
	old := &Disk{dir: filepath.Join(from, "blocks")}
	cache := &blockCache{dir: filepath.Join(from, "cache")}
	group, inner := errgroup.WithContext(ctx)
	group.SetLimit(4)
	var missing atomic.Int64
	var gone lostBlocks
	for hash, size := range hashes {
		group.Go(func() error {
			data, err := large(inner, old, hash)
			if err != nil && opt.Apart {
				if kept, e := os.ReadFile(cache.file(hash)); e == nil && api.HashBlock(kept) == hash {
					data, err = kept, nil
				}
			}
			if inner.Err() != nil {
				return inner.Err()
			} else if errors.Is(err, fs.ErrPermission) {
				return fmt.Errorf("cannot read the backup, so nothing was restored: %w", err)
			} else if err != nil {
				gone.add(hash)
				if !sent[hash] {
					missing.Add(1)
				}
				return nil
			}
			if int64(len(data)) != size {
				return fmt.Errorf("block %s has %d bytes instead of %d", hash, len(data), size)
			}
			if onDisk {
				if there, err := copiedBlock(disk, hash, size, true); err != nil || there {
					return err
				}
				return disk.replace(hash, data)
			}
			return blocks.Put(inner, hash, data)
		})
	}
	if err := group.Wait(); err != nil {
		return 0, err
	}
	small, err := damagedSmall(ctx, fresh)
	if err != nil {
		return 0, err
	}
	for hash, used := range small {
		gone.add(hash)
		if used {
			missing.Add(1)
		}
	}
	if lost = int(missing.Load()); lost > 0 && !opt.Damaged {
		problem := fmt.Sprintf("%d blocks in this backup are missing or damaged", lost)
		if lost == 1 {
			problem = "1 block in this backup is missing or damaged"
		}
		return lost, fmt.Errorf("%s, so nothing was restored. Run bonito admin verify --data %q for details. Add --damaged to restore the rest", problem, from)
	}

	if err := gone.forget(ctx, fresh); err != nil {
		return lost, err
	}
	if err := renew(ctx, fresh, opt.Bucket, id); err != nil {
		return lost, err
	}
	if opt.Apart {
		if err := apartFromShared(ctx, fresh); err != nil {
			return lost, err
		}
	}
	// Versions saved since the backup was made had numbers that come again.
	if err := onDatabase(ctx, databaseURL(fresh), func(q *conn) error {
		if err := errors.Join(jump(q), end(q, opt.End)); err != nil {
			return err
		}
		return q.exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	}); err != nil {
		return lost, err
	}
	if err := stage.install(ctx); err != nil {
		return lost, err
	}
	err = syncDir(to)
	if opt.Bucket != "" {
		err = errors.Join(err, removeAll(filepath.Join(to, claimFile)))
	}
	return lost, err
}

// A read-only backup may prevent opening or creating the lock file.
// Never ignore a failure to lock a file that was successfully opened.
func readOnlyBackupLock(err error) bool {
	var path *os.PathError
	if !errors.As(err, &path) || path.Op != "open" {
		return false
	}
	const writeProtect = syscall.Errno(19) // Windows ERROR_WRITE_PROTECT
	if !errors.Is(err, fs.ErrPermission) && !errors.Is(err, syscall.EROFS) &&
		!(runtime.GOOS == "windows" && errors.Is(err, writeProtect)) {
		return false
	}
	// Windows also reports access denied when the lock is a directory.
	info, err := os.Lstat(path.Path)
	return errors.Is(err, fs.ErrNotExist) || err == nil && info.Mode().IsRegular()
}

func lockError(err error, dir string) error {
	if lockBusy(err) {
		return fmt.Errorf("%s is in use by a server or a backup", dir)
	}
	return fmt.Errorf("cannot use %s: %w", dir, err)
}

// inside reports whether a folder is another one or below it. It need not exist yet.
func inside(dir, other string) bool {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	for {
		if same(dir, other) {
			return true
		}
		up := filepath.Dir(dir)
		if up == dir {
			return false
		}
		dir = up
	}
}

// People lists everyone with an account.
func (s *Store) People(ctx context.Context) ([]api.User, error) {
	var all []api.User
	err := s.read(ctx, func(q *conn) error {
		var err error
		all, err = q.people()
		return err
	})
	return all, err
}

func (q *conn) people() ([]api.User, error) {
	all := []api.User{}
	return all, q.each(`SELECT id, name, admin FROM users ORDER BY created, id`, nil, func(rows *sql.Rows) (bool, error) {
		var u api.User
		err := rows.Scan(&u.ID, &u.Name, &u.Admin)
		all = append(all, u)
		return true, err
	})
}

// DriveUse is a drive as the person who looks after the server sees it.
type DriveUse struct {
	ID      string     `json:"id"`
	Name    string     `json:"name"`
	Bytes   int64      `json:"bytes"`             // with every earlier version
	Quota   int64      `json:"quota,omitempty"`   // 0 for none
	Deleted *time.Time `json:"deleted,omitempty"` // it can still be brought back
	Gone    *time.Time `json:"gone,omitempty"`    // when a deleted one is removed for good
}

// DriveUses lists every drive, also the deleted ones.
func (s *Store) DriveUses(ctx context.Context) ([]DriveUse, error) {
	all := []DriveUse{}
	err := s.read(ctx, func(q *conn) error {
		return q.each(`SELECT id, name, bytes, quota, deleted FROM drives WHERE n > 0 AND (deleted IS NULL OR deleted <> ?) ORDER BY deleted, name, id`, []any{purging}, func(rows *sql.Rows) (bool, error) {
			var d DriveUse
			var at sql.NullInt64
			err := rows.Scan(&d.ID, &d.Name, &d.Bytes, &d.Quota, &at)
			if at.Valid {
				deleted := time.Unix(0, at.Int64).UTC()
				gone := deleted.Add(purgeAfter)
				d.Deleted, d.Gone = &deleted, &gone
			}
			all = append(all, d)
			return true, err
		})
	})
	return all, err
}

// Undelete brings a deleted drive back for everyone who was in it.
func (s *Store) Undelete(ctx context.Context, drive string) error {
	return s.write(ctx, func(t *txn) error {
		n, err := t.run(`UPDATE drives SET deleted = NULL WHERE id = ? AND deleted <> ?`, drive, purging)
		if err == nil && n == 0 {
			return api.Errorf(api.CodeNotFound, "There is no deleted drive with the id %s.", drive)
		}
		t.onCommit(s.hub.accessChanged)
		return err
	})
}

// purging is when a drive was deleted that is being removed for good.
const purging = 1

// purgeOld removes the drives that were deleted too long ago to come back, and
// finishes what an interrupted purge left.
func (s *Store) purgeOld(ctx context.Context, now time.Time) error {
	var old []string
	if err := s.read(ctx, func(q *conn) error {
		return q.each(`SELECT id FROM drives WHERE deleted < ?`, []any{now.Add(-purgeAfter).UnixNano()}, func(rows *sql.Rows) (bool, error) {
			var id string
			err := rows.Scan(&id)
			old = append(old, id)
			return true, err
		})
	}); err != nil {
		return err
	}
	for _, id := range old {
		if err := s.purge(ctx, id); err != nil && api.CodeOf(err) != api.CodeNotFound { // drafts go with their drive
			return err
		}
	}
	return nil
}
