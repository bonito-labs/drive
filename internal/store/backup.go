package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/sync/errgroup"

	"github.com/bonito-labs/drive/internal/api"
)

// BackupResult says what a backup holds.
type BackupResult struct {
	Blocks int   `json:"blocks"` // large blocks in the backup
	Copied int   `json:"copied"` // of those, new since the last one
	Bytes  int64 `json:"bytes"`  // copied
}

// Backup writes everything to a folder while the server keeps working. The
// result is a data folder: to restore, start a server on it or on a copy. A
// second backup to the same folder copies only new blocks. Until the last step
// the folder still holds the earlier backup. With check it reads the blocks of
// that one too, and copies those that are damaged again.
func (s *Store) Backup(ctx context.Context, dir string, check bool) (BackupResult, error) {
	var result BackupResult
	shared := s.shared()
	if shared != nil && shared.objects == nil {
		return result, errors.New("the large files of this data are in storage that several computers share, and this command has no access to it. Nothing was backed up")
	}
	if inside(dir, s.dir) || inside(s.dir, dir) {
		return result, errors.New("choose a folder for the backup away from the server's own")
	}
	if err := follows(dir); err != nil {
		return result, fmt.Errorf("%s holds a copy of a server. Choose another folder for the backup", dir)
	}
	if _, err := os.Stat(filepath.Join(dir, "blocks")); errors.Is(err, fs.ErrNotExist) {
		// One that stopped at once left only its lock.
		if files, _ := os.ReadDir(dir); len(files) > 1 || len(files) == 1 && files[0].Name() != "lock" {
			return result, fmt.Errorf("%s has other files in it. Choose a new or empty folder for the backup", dir)
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return result, err
	}
	lock, err := lockFile(filepath.Join(dir, "lock"))
	if err != nil {
		return result, lockError(err, dir)
	}
	defer lock.Close()
	stage, err := stageCopy(ctx, s.dir, dir, true)
	if err != nil {
		return result, err
	}
	defer stage.discard()
	blocks, err := NewDisk(filepath.Join(dir, "blocks"))
	if err != nil {
		return result, err
	}
	fresh := filepath.Join(stage.dir, databaseFile)
	if _, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, fresh); err != nil {
		return result, fmt.Errorf("copying the database: %w", err)
	}
	if err := renew(ctx, fresh, "", ""); err != nil {
		return result, err
	}
	hashes, sent, _, err := largeBlocks(ctx, fresh)
	if err != nil {
		return result, err
	}

	result.Blocks = len(hashes)
	group, inner := errgroup.WithContext(ctx)
	group.SetLimit(4)
	batch := backupBlocks{source: s, dest: blocks, check: check, readFile: os.ReadFile, sent: sent}
	if shared != nil {
		if batch.names, err = namesIn(ctx, fresh); err != nil {
			return result, err
		}
	}
	for hash, size := range hashes {
		group.Go(func() error { return batch.copy(inner, hash, size) })
	}
	if err := group.Wait(); err != nil {
		return result, err
	}
	if err := batch.gone.forget(ctx, fresh); err != nil {
		return result, err
	}
	if shared != nil {
		if err := apartFromShared(ctx, fresh); err != nil {
			return result, err
		}
	}
	result.Copied, result.Bytes = int(batch.copied.Load()), batch.bytes.Load()
	if err := stage.install(ctx); err != nil {
		return result, err
	}
	return result, syncDir(dir)
}

// apartFromShared turns a copy of a shared database into one for a server alone.
func apartFromShared(ctx context.Context, name string) error {
	return onDatabase(ctx, databaseURL(name), func(q *conn) error {
		for _, text := range []string{`DELETE FROM named`, `DELETE FROM dropped`, `DELETE FROM meta WHERE key IN ('sweep', 'swept', 'cleaned', 'turn')`} {
			if err := q.exec(text); err != nil {
				return err
			}
		}
		return q.each(`PRAGMA wal_checkpoint(TRUNCATE)`, nil, func(*sql.Rows) (bool, error) { return true, nil })
	})
}

type backupBlocks struct {
	source        *Store
	dest          *Disk
	check         bool
	readFile      func(string) ([]byte, error)
	sent          map[string]bool
	names         map[string]string // of the objects when the database was copied
	gone          lostBlocks
	copied, bytes atomic.Int64
}

func (b *backupBlocks) copy(ctx context.Context, hash string, size int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	name := b.dest.file(hash)
	before, err := blockInfo(name)
	if err != nil {
		return err
	}
	there, readErr := blockMatches(name, hash, size, before, b.check, b.readFile)
	if there {
		return nil
	}
	data, err := b.source.large(ctx, hash)
	if name := b.names[hash]; name != "" && errors.Is(err, fs.ErrNotExist) {
		data, err = b.source.shared().at(ctx, name, hash) // unused since then, but kept for a while
	}
	if err != nil && (readErr != nil || errors.Is(err, fs.ErrPermission)) {
		return errors.Join(readErr, fmt.Errorf("copying block %s: %w", hash, err))
	}
	if errors.Is(err, fs.ErrNotExist) && b.sent[hash] {
		b.gone.add(hash) // its time ran out since the database was copied
		return nil
	} else if err != nil {
		if lost, e := b.source.isLost(ctx, hash); e != nil || lost {
			return e // there is nothing to copy until someone sends it again
		}
		return fmt.Errorf("copying block %s: %w", hash, err)
	}
	if int64(len(data)) != size {
		return errors.Join(readErr, fmt.Errorf("block %s has %d bytes instead of %d", hash, len(data), size))
	}
	if readErr != nil {
		// Repair only the regular file we tried to read, even if fetching
		// its verified contents from the server took a long time.
		now, err := os.Lstat(name)
		if err != nil {
			return errors.Join(readErr, err)
		}
		if !now.Mode().IsRegular() || !os.SameFile(before, now) || before.Size() != now.Size() || !before.ModTime().Equal(now.ModTime()) {
			return errors.Join(readErr, fmt.Errorf("%s changed while copying. Check the folder and try again", name))
		}
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(readErr, err)
	}
	if err := b.dest.replace(hash, data); err != nil {
		return errors.Join(readErr, err)
	}
	b.copied.Add(1)
	b.bytes.Add(size)
	return nil
}

// copiedBlock checks the destination before replacing a block.
func copiedBlock(d *Disk, hash string, size int64, check bool) (bool, error) {
	name := d.file(hash)
	info, err := blockInfo(name)
	if err != nil {
		return false, err
	}
	return blockMatches(name, hash, size, info, check, os.ReadFile)
}

// lstat is os.Lstat for a file that is compared later. Windows looks up which
// file it is only when it is compared, and by then the name can be another's.
func lstat(name string) (fs.FileInfo, error) {
	info, err := os.Lstat(name)
	if err == nil {
		os.SameFile(info, info)
	}
	return info, err
}

func blockInfo(name string) (fs.FileInfo, error) {
	info, err := lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular block file", name)
	}
	return info, nil
}

func blockMatches(name, hash string, size int64, info fs.FileInfo, check bool, readFile func(string) ([]byte, error)) (bool, error) {
	if info == nil || info.Size() != size || size > api.BlockSize {
		return false, nil
	}
	if !check {
		return true, nil
	}
	data, err := readFile(name)
	return err == nil && api.HashBlock(data) == hash, err
}

type stagedCopy struct {
	dir, to string
	files   []string
	before  map[string]fs.FileInfo
}

func (s *stagedCopy) remember(path string) (fs.FileInfo, error) {
	info, err := lstat(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	s.before[path] = info
	return info, nil
}

// stageCopy checks the destination under its lock. A log can hold the only
// copy of committed writes, even when the database itself was moved away.
func stageCopy(ctx context.Context, from, to string, backup bool) (*stagedCopy, error) {
	stage := &stagedCopy{to: to, before: make(map[string]fs.FileInfo)}
	name := filepath.Join(to, databaseFile)
	info, err := stage.remember(name)
	if err != nil {
		return nil, err
	}
	previous := info != nil
	if previous && (!backup || !info.Mode().IsRegular()) {
		return nil, fmt.Errorf("%s has data already. Choose a new folder, or stop its server and move that folder away first", to)
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if info, err := stage.remember(name + suffix); err != nil {
			return nil, err
		} else if info != nil {
			return nil, fmt.Errorf("%s already exists. Keep it with its original database and choose a new folder", name+suffix)
		}
	}
	if previous {
		// A folder called blocks alone does not identify a Bonito backup.
		url, _, _ := strings.Cut(databaseURL(name), "?")
		var epoch string
		err := onDatabase(ctx, url+"?immutable=1", func(q *conn) error {
			_, err := q.get(`SELECT value FROM meta WHERE key = 'epoch'`, nil, &epoch)
			return err
		})
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil || epoch == "" {
			return nil, fmt.Errorf("cannot confirm that %s is a Bonito backup. Choose a new folder", name)
		}
	}
	if err := stage.prepare(from, previous); err != nil {
		return nil, err
	}
	if backup && !previous {
		// A retry can recognize this folder even if staging was interrupted.
		if err := os.MkdirAll(filepath.Join(to, "blocks"), 0o700); err != nil {
			return nil, err
		}
	}
	stage.dir, err = os.MkdirTemp(to, ".bonito-copy-")
	if err != nil {
		return nil, err
	}
	if previous {
		err = stage.increment(from)
	} else {
		err = copyBeside(from, stage.dir)
	}
	if err != nil {
		stage.discard()
		return nil, err
	}
	return stage, nil
}

func (s *stagedCopy) prepare(from string, previous bool) error {
	for _, file := range beside {
		dest := filepath.Join(s.to, file)
		old, err := s.remember(dest)
		if err != nil {
			return err
		}
		fresh := filepath.Join(from, file)
		next, err := s.remember(fresh)
		if err != nil {
			return err
		}
		if old == nil && next == nil {
			continue
		}
		if next != nil && !next.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", fresh)
		}
		if old != nil {
			if !old.Mode().IsRegular() || next == nil {
				return fmt.Errorf("%s already exists. Choose a new folder", dest)
			}
			if old.Size() == next.Size() {
				a, err1 := os.ReadFile(dest)
				b, err2 := os.ReadFile(fresh)
				if err := errors.Join(err1, err2); err != nil {
					return err
				}
				if bytes.Equal(a, b) {
					continue // an earlier attempt may have installed it
				}
			}
			if !previous {
				return fmt.Errorf("%s already exists. Choose a new folder", dest)
			}
		}
		// Joined computers remember the key. Never replace either file.
		if old != nil && file != "name" {
			return fmt.Errorf("%s differs from the earlier backup. Keep that backup and choose a new folder", dest)
		}
		s.files = append(s.files, file)
	}
	return nil
}

// First sharing can add a pair to an earlier unshared backup. A retry
// can also finish a matching key that was installed before a stop.
func (s *stagedCopy) increment(from string) error {
	for _, file := range s.files {
		if err := copyFile(filepath.Join(from, file), filepath.Join(s.dir, file)); err != nil {
			return err
		}
	}
	if !slices.Contains(s.files, "tls.crt") {
		if slices.Contains(s.files, "tls.key") {
			return errors.New("cannot add a private key without a new certificate. Check the server files before trying again")
		}
		return nil
	}
	key := filepath.Join(s.dir, "tls.key")
	if !slices.Contains(s.files, "tls.key") {
		key = filepath.Join(s.to, "tls.key")
	}
	if _, err := tls.LoadX509KeyPair(filepath.Join(s.dir, "tls.crt"), key); err != nil {
		return fmt.Errorf("cannot add the server's certificate. Check that it has a matching private key and try again: %w", err)
	}
	return nil
}

func unchangedCopyFile(path string, before fs.FileInfo) bool {
	now, err := os.Lstat(path)
	if before == nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	return err == nil && os.SameFile(before, now) && before.Size() == now.Size() && before.ModTime().Equal(now.ModTime())
}

// install rolls the server files back if a later rename fails. Leave any
// earlier file we cannot put back in the private staging folder.
func (s *stagedCopy) install(ctx context.Context) (err error) {
	fresh := filepath.Join(s.dir, databaseFile)
	if err := syncFile(fresh); err != nil {
		return err
	}
	// Copying blocks can take hours. Other programs do not take Bonito's lock.
	for path, before := range s.before {
		if !unchangedCopyFile(path, before) {
			return fmt.Errorf("%s changed while copying. Check the folder and try again", path)
		}
	}
	for _, file := range s.files {
		if err := ctx.Err(); err != nil {
			return err
		}
		src, dest := filepath.Join(s.dir, file), filepath.Join(s.to, file)
		installed, statErr := lstat(src)
		if statErr != nil {
			return statErr
		}
		if !installed.Mode().IsRegular() || !unchangedCopyFile(dest, s.before[dest]) {
			return fmt.Errorf("cannot install %s. Check the folder and try again", dest)
		}
		previous := ""
		if s.before[dest] != nil {
			// Only the display name can change. Keep the live name in
			// place until its replacement is ready.
			previous = src + ".previous"
			if err := copyFile(dest, previous); err != nil {
				return err
			}
		}
		if err := os.Rename(src, dest); err != nil {
			if previous != "" {
				return errors.Join(err, os.Remove(previous))
			}
			return err
		}
		defer func() {
			if err == nil {
				if previous != "" {
					os.Remove(previous)
				}
			} else if undo := s.undoFile(file, previous, installed); undo != nil {
				err = errors.Join(err, undo)
			}
		}()
		// The key must reach disk before the certificate.
		if err := syncDir(s.to); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Rename(fresh, filepath.Join(s.to, databaseFile))
}

func (s *stagedCopy) undoFile(file, previous string, installed fs.FileInfo) error {
	dest := filepath.Join(s.to, file)
	if !unchangedCopyFile(dest, installed) {
		if previous != "" {
			return fmt.Errorf("%s changed again. The earlier copy is in %s", dest, previous)
		}
		return fmt.Errorf("%s changed again. Check it before retrying", dest)
	}
	if previous != "" {
		return os.Rename(previous, dest)
	}
	// Undo runs in reverse order. If the certificate could not be removed,
	// keep the key with it.
	if file == "tls.key" && !unchangedCopyFile(filepath.Join(s.to, "tls.crt"), nil) {
		return fmt.Errorf("kept %s because a certificate is still present", dest)
	}
	return os.Remove(dest)
}

func (s *stagedCopy) discard() {
	// Never sweep by prefix. Even another interrupted run's files may be wanted.
	for _, file := range beside {
		os.Remove(filepath.Join(s.dir, file))
	}
	name := filepath.Join(s.dir, databaseFile)
	removeAll(name, name+"-wal", name+"-shm", name+"-journal")
	os.Remove(s.dir)
}

func same(a, b string) bool {
	x, err1 := os.Stat(a)
	y, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(x, y)
}

func removeAll(names ...string) error {
	for _, name := range names {
		if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func syncFile(name string) error {
	f, err := os.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	return errors.Join(flush(f), f.Close())
}

// lostBlocks are blocks that a copy of the data does not have.
type lostBlocks struct {
	mu     sync.Mutex
	hashes []string
}

func (l *lostBlocks) add(hash string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.hashes = append(l.hashes, hash)
}

// forget records that a database does not have these blocks, so that it asks for them again.
func (l *lostBlocks) forget(ctx context.Context, name string) error {
	if len(l.hashes) == 0 {
		return nil
	}
	db, err := sql.Open("sqlite", databaseURL(name))
	if err != nil {
		return err
	}
	defer db.Close()
	for _, hash := range l.hashes {
		for _, text := range []string{
			`DELETE FROM uploads WHERE hash = ?`,
			`INSERT INTO lost (hash) VALUES (?) ON CONFLICT DO NOTHING`,
			`DELETE FROM small WHERE block = (SELECT n FROM blocks WHERE hash = ?)`,
		} {
			if _, err := db.ExecContext(ctx, text, raw(hash)); err != nil {
				return err
			}
		}
	}
	if _, err := db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return err
	}
	return db.Close()
}

// largeBlocks finds the size of each block outside a database that is needed,
// those that were only sent and are in no file yet, and the bucket they are in, if any.
func largeBlocks(ctx context.Context, name string) (sizes map[string]int64, sent map[string]bool, bucket string, err error) {
	db, err := sql.Open("sqlite", databaseURL(name))
	if err != nil {
		return nil, nil, "", err
	}
	defer db.Close()
	if err := db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'bucket'`).Scan(&bucket); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, "", err
	}
	// A backup from an earlier version has no such table.
	var shared bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE name = 'named')`).Scan(&shared); err != nil {
		return nil, nil, "", err
	}
	if shared {
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM named)`).Scan(&shared); err != nil {
			return nil, nil, "", err
		} else if shared {
			bucket = "storage that several computers share"
		}
	}
	rows, err := db.QueryContext(ctx, `SELECT hash, size, used FROM (SELECT hash, size, EXISTS (SELECT 1 FROM uses u WHERE u.block = b.n) AS used FROM blocks b WHERE size > ?) b2
		WHERE used OR EXISTS (SELECT 1 FROM uploads p WHERE p.hash = b2.hash)`, api.MaxInline)
	if err != nil {
		return nil, nil, "", err
	}
	defer rows.Close()
	sizes, sent = map[string]int64{}, map[string]bool{}
	for rows.Next() {
		var hash []byte
		var size int64
		var used bool
		if err := rows.Scan(&hash, &size, &used); err != nil {
			return nil, nil, "", err
		}
		if len(hash) != sha256.Size {
			return nil, nil, "", fmt.Errorf("block has an invalid hash of %d bytes", len(hash))
		}
		if size > api.BlockSize {
			return nil, nil, "", fmt.Errorf("block %x has an invalid size of %d bytes", hash, size)
		}
		sizes[hex.EncodeToString(hash)] = size
		if !used {
			sent[hex.EncodeToString(hash)] = true
		}
	}
	return sizes, sent, bucket, rows.Err()
}

// large reads a block from outside the database, checking it.
func (s *Store) large(ctx context.Context, hash string) ([]byte, error) {
	return large(ctx, s.blobs, hash)
}

func large(ctx context.Context, from Blobs, hash string) ([]byte, error) {
	data, err := whole(ctx, from, hash)
	if d, ok := from.(*Disk); ok && err != nil && ctx.Err() == nil {
		// A block that is damaged here may have reached the bucket before.
		if b := d.next.Load(); b != nil {
			if good, e := whole(ctx, b, hash); e == nil {
				return good, nil
			}
		}
	}
	return data, err
}

func whole(ctx context.Context, from Blobs, hash string) ([]byte, error) {
	r, err := from.Get(ctx, hash, 0, api.BlockSize)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	if api.HashBlock(data) != hash {
		return nil, fmt.Errorf("block %s is damaged", hash)
	}
	return data, nil
}

// Checked says what a check looked at and what is wrong.
type Checked struct {
	Drives   int      `json:"drives"`
	Versions int      `json:"versions"`
	Blocks   int      `json:"blocks"`
	Problems []string `json:"problems"` // empty when everything is in order
}

const maxProblems = 100

// Verify checks the database and that every version of every file has its
// blocks. With contents it also reads each block and compares its hash.
func (s *Store) Verify(ctx context.Context, contents bool) (Checked, error) {
	c := Checked{Problems: []string{}}
	wrong := func(format string, args ...any) {
		if len(c.Problems) < maxProblems {
			c.Problems = append(c.Problems, fmt.Sprintf(format, args...))
		}
	}
	blobs := s.blobs
	if b := s.shared(); b != nil {
		blobs = b.direct() // the cache of this computer proves nothing about the bucket
	}
	there := map[string]int64{}
	if err := blobs.List(ctx, func(hash string, size int64) error { there[hash] = size; return nil }); err != nil {
		return c, err
	}
	var found, late []string
	err := s.apart(func(q *conn) error {
		if err := q.each(`PRAGMA integrity_check`, nil, func(rows *sql.Rows) (bool, error) {
			var line string
			err := rows.Scan(&line)
			if line != "ok" {
				wrong("database: %s", line)
			}
			return true, err
		}); err != nil {
			return err
		}
		for _, count := range []struct {
			text string
			into *int
		}{{`SELECT COUNT(*) FROM drives`, &c.Drives}, {`SELECT COUNT(*) FROM changes WHERE until > seq`, &c.Versions}, {`SELECT COUNT(*) FROM blocks`, &c.Blocks}} {
			if _, err := q.get(count.text, nil, count.into); err != nil {
				return err
			}
		}
		// A drive that is being purged, 1 or 2, is no longer whole.
		for _, rule := range []struct{ text, says string }{
			{`SELECT d.id || ' ends at ' || d.seq FROM drives d WHERE COALESCE(d.deleted, 9) > 2 AND d.seq <> (SELECT COALESCE(MAX(k.seq), (SELECT f.seq FROM drafts f WHERE f.n = d.n), 0) FROM commits k WHERE k.drive = d.n) AND (d.jumped = 0 OR d.seq <> d.jumped)`, "drive %s, but its log does not"},
			{`SELECT drive || '/' || id FROM changes WHERE until > seq AND drive NOT IN (SELECT n FROM drives WHERE deleted <= 2) GROUP BY drive, id HAVING SUM(until = 9223372036854775807) <> 1`, "entry %s does not have one current version"},
			{`SELECT c.drive || '/' || c.path FROM changes c WHERE c.until = 9223372036854775807 AND c.parent <> 'root' AND c.drive NOT IN (SELECT n FROM drives WHERE deleted <= 2)
				AND NOT EXISTS (SELECT 1 FROM changes p WHERE p.id = c.parent AND p.drive IN (c.drive, (SELECT f.parent FROM drafts f WHERE f.n = c.drive)))`, "%s is in a folder that does not exist"},
			{`SELECT c.drive || '/' || c.path || ' at ' || c.seq FROM changes c WHERE c.kind = 'file' AND c.size > 0 AND NOT EXISTS (SELECT 1 FROM contents t WHERE t.cid = c.cid) AND NOT EXISTS (SELECT 1 FROM blocks b WHERE b.hash = c.cid)`, "%s has no content"},
			{`SELECT c.drive || '/' || c.path FROM changes c WHERE c.until = 9223372036854775807 AND c.drive > 0 AND c.parent <> 'root' AND c.drive NOT IN (SELECT n FROM drives WHERE deleted <= 2)
				AND NOT EXISTS (SELECT 1 FROM latest l WHERE l.drive = c.drive AND l.folder = c.parent AND l.seq >= c.seq)`, "the folder of %s does not know when it changed"},
			{`SELECT block FROM (SELECT DISTINCT block FROM uses) u WHERE NOT EXISTS (SELECT 1 FROM blocks b WHERE b.n = u.block)`, "block number %s is used but not stored"},
			{`SELECT d.id || ' says ' || d.bytes FROM drives d WHERE COALESCE(d.deleted, 9) > 2 AND d.n > 0 AND d.bytes <> (SELECT COALESCE(SUM(b.size), 0) FROM (SELECT DISTINCT block FROM uses WHERE drive = d.n) u JOIN blocks b ON b.n = u.block)`,
				"the size of drive %s, which is wrong"},
			{`SELECT lower(hex(b.hash)) FROM blocks b WHERE b.size <= 65536 AND NOT EXISTS (SELECT 1 FROM small s WHERE s.block = b.n)`, "block %s has no data"},
		} {
			if err := q.each(rule.text, nil, func(rows *sql.Rows) (bool, error) {
				var what string
				err := rows.Scan(&what)
				wrong(rule.says, what)
				return len(c.Problems) < maxProblems, err
			}); err != nil {
				return err
			}
		}
		return q.each(`SELECT hash, size FROM blocks b WHERE size > 65536 AND EXISTS (SELECT 1 FROM uses u WHERE u.block = b.n)`, nil, func(rows *sql.Rows) (bool, error) {
			var hash []byte
			var size int64
			if err := rows.Scan(&hash, &size); err != nil {
				return false, err
			}
			if len(hash) != sha256.Size {
				wrong("block has an invalid hash of %d bytes", len(hash))
				return true, nil
			}
			name := hex.EncodeToString(hash)
			if size > api.BlockSize {
				wrong("block %s has an invalid size of %d bytes", name, size)
				return true, nil
			}
			if got, ok := there[name]; !ok {
				late = append(late, name) // a server may have saved it since the list was made
				there[name] = size
			} else if got != size {
				wrong("block %s has %d bytes instead of %d", name, got, size)
			} else {
				found = append(found, name)
			}
			return true, nil
		})
	})
	if err != nil {
		return c, err
	}
	for _, hash := range late {
		if ok, err := blobs.Has(ctx, hash, there[hash]); ctx.Err() != nil {
			return c, ctx.Err()
		} else if err != nil || !ok {
			wrong("block %s is missing or has the wrong size", hash)
		} else {
			found = append(found, hash)
		}
	}
	if !contents {
		return c, nil
	}
	for _, hash := range found {
		if data, err := large(ctx, blobs, hash); ctx.Err() != nil {
			return c, ctx.Err()
		} else if err != nil {
			wrong("block %s cannot be read: %s", hash, strings.TrimSpace(err.Error()))
		} else if int64(len(data)) != there[hash] {
			wrong("block %s has %d bytes instead of %d", hash, len(data), there[hash])
		}
	}
	err = s.read(ctx, func(q *conn) error {
		return q.each(`SELECT b.hash, s.data FROM small s JOIN blocks b ON b.n = s.block`, nil, func(rows *sql.Rows) (bool, error) {
			var hash, data []byte
			err := rows.Scan(&hash, &data)
			if name := hex.EncodeToString(hash); err == nil && api.HashBlock(data) != name {
				wrong("block %s is damaged", name)
			}
			return ctx.Err() == nil, errors.Join(err, ctx.Err())
		})
	})
	return c, err
}
