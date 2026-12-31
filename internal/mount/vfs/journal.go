package vfs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// journal keeps what the mount must remember across a crash. Rows are queued
// while the caller holds the file system lock, and a transaction starts only
// when nobody holds it, so a change is on disk as a whole or not at all.
type journal struct {
	db     *sql.DB
	change sync.Locker // held by whoever is in the middle of a change

	mu      sync.Mutex
	cond    sync.Cond
	rows    map[uint64][]byte // nil deletes
	meta    map[string]string
	blocks  map[string][]string
	after   []func() // to do once the batch is on disk
	durable bool
	queued  uint64 // number of the batch being filled
	written uint64 // last batch on disk
	tried   uint64 // last batch attempted
	err     error  // why batches after written are not on disk
	closed  bool
	crashed bool // see abandon
	done    chan struct{}
}

const journalFile = "journal.db"

func openJournal(dir string, change sync.Locker) (*journal, error) {
	path := (&url.URL{Scheme: "file", OmitHost: true, Path: filepath.ToSlash(filepath.Join(dir, journalFile))}).String()
	db, err := sql.Open("sqlite", path+"?_pragma=journal_mode(wal)&_pragma=synchronous(normal)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS nodes (ino INTEGER PRIMARY KEY, node BLOB NOT NULL);
		CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL) WITHOUT ROWID;
		CREATE TABLE IF NOT EXISTS manifests (cid TEXT PRIMARY KEY, blocks TEXT NOT NULL) WITHOUT ROWID;`); err != nil {
		db.Close()
		return nil, fmt.Errorf("Cannot open the files kept for this mount in %s: %w", dir, diskErr(err))
	}
	j := &journal{db: db, change: change, rows: map[uint64][]byte{}, meta: map[string]string{}, blocks: map[string][]string{}, queued: 1, done: make(chan struct{})}
	j.cond.L = &j.mu
	go j.run()
	return j, nil
}

func (j *journal) load(node func(rec) error) (map[string]string, error) {
	rows, err := j.db.Query(`SELECT ino, node FROM nodes ORDER BY ino`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ino uint64
		var data []byte
		if err := rows.Scan(&ino, &data); err != nil {
			return nil, err
		}
		var r rec
		if err := json.Unmarshal(data, &r); err != nil {
			return nil, fmt.Errorf("The record of file %d is damaged: %w", ino, err)
		}
		if err := node(r); err != nil {
			return nil, err
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	meta := map[string]string{}
	pairs, err := j.db.Query(`SELECT key, value FROM meta`)
	if err != nil {
		return nil, err
	}
	defer pairs.Close()
	for pairs.Next() {
		var k, v string
		if err := pairs.Scan(&k, &v); err != nil {
			return nil, err
		}
		meta[k] = v
	}
	return meta, pairs.Err()
}

func (j *journal) put(r *rec) {
	data, _ := json.Marshal(r)
	j.queue(func() { j.rows[uint64(r.Ino)] = data })
}

func (j *journal) drop(ino uint64)       { j.queue(func() { j.rows[ino] = nil }) }
func (j *journal) set(key, value string) { j.queue(func() { j.meta[key] = value }) }

func (j *journal) queue(add func()) {
	j.mu.Lock()
	add()
	j.mu.Unlock()
	j.cond.Broadcast()
}

// then runs do once everything queued so far is on disk. After a crash it may
// never run.
func (j *journal) then(do func()) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.after = append(j.after, do)
}

// keepManifest remembers the blocks of some content.
func (j *journal) keepManifest(cid string, blocks []string) {
	j.queue(func() { j.blocks[cid] = blocks })
}

func (j *journal) manifest(ctx context.Context, cid string) ([]string, bool) {
	j.mu.Lock()
	blocks, ok := j.blocks[cid]
	j.mu.Unlock()
	if ok {
		return blocks, true
	}
	var list string
	if j.db.QueryRowContext(ctx, `SELECT blocks FROM manifests WHERE cid = ?`, cid).Scan(&list) != nil {
		return nil, false
	}
	return strings.Fields(list), true
}

// flush waits until all that was queued before the call is on disk. Durable
// also makes it survive a power cut.
func (j *journal) flush(durable bool) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	want := j.queued
	if len(j.rows)+len(j.meta)+len(j.blocks) == 0 {
		want--
	}
	if durable {
		j.durable, want = true, j.queued
	}
	j.cond.Broadcast()
	for j.written < want && !j.closed {
		if j.tried >= want && j.err != nil {
			return j.err
		}
		j.cond.Wait()
	}
	if j.written < want {
		return syscall.EIO
	}
	return nil
}

func (j *journal) pending() bool {
	return len(j.rows)+len(j.meta)+len(j.blocks) != 0 || j.durable
}

func (j *journal) run() {
	defer close(j.done)
	j.mu.Lock()
	defer j.mu.Unlock()
	for {
		for !j.pending() && !j.closed {
			j.cond.Wait()
		}
		j.mu.Unlock()
		j.change.Lock()
		j.mu.Lock()
		j.change.Unlock()
		if j.crashed {
			return
		}
		if !j.pending() {
			if j.closed {
				return
			}
			continue
		}
		rows, meta, blocks, durable, batch := j.rows, j.meta, j.blocks, j.durable, j.queued
		after := j.after
		j.after = nil
		j.rows, j.meta, j.blocks, j.durable = map[uint64][]byte{}, map[string]string{}, map[string][]string{}, false
		j.queued++
		j.mu.Unlock()
		err := j.write(rows, meta, blocks, durable)
		if err == nil {
			for _, do := range after {
				do()
			}
		}
		j.mu.Lock()
		j.tried, j.err = batch, err
		if err == nil {
			j.written = batch
		} else {
			// A new batch or durable flush may have arrived during write.
			// Check before merging the failed batch so it cannot wake itself.
			more := j.pending()
			// Nothing is forgotten: what failed goes out with the next batch.
			j.after = append(after, j.after...)
			for k, v := range rows {
				if _, newer := j.rows[k]; !newer {
					j.rows[k] = v
				}
			}
			for k, v := range meta {
				if _, newer := j.meta[k]; !newer {
					j.meta[k] = v
				}
			}
			for k, v := range blocks {
				j.blocks[k] = v
			}
			if j.closed {
				j.cond.Broadcast()
				return
			}
			j.cond.Broadcast()
			if !more {
				j.cond.Wait()
			}
			continue
		}
		j.cond.Broadcast()
	}
}

func (j *journal) write(rows map[uint64][]byte, meta map[string]string, blocks map[string][]string, durable bool) (err error) {
	defer func() { err = diskErr(err) }()
	if durable {
		if _, err := j.db.Exec(`PRAGMA synchronous = full`); err != nil {
			return err
		}
		defer j.db.Exec(`PRAGMA synchronous = normal`)
		// A transaction without changes would not be synced.
		meta["synced"] = fmt.Sprint(j.tried)
	}
	tx, err := j.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	put, err := tx.Prepare(`INSERT INTO nodes (ino, node) VALUES (?, ?) ON CONFLICT (ino) DO UPDATE SET node = excluded.node`)
	if err != nil {
		return err
	}
	// In random order a large batch outgrows SQLite's page cache and writes the same pages again and again.
	for _, ino := range slices.Sorted(maps.Keys(rows)) {
		data := rows[ino]
		if data == nil {
			_, err = tx.Exec(`DELETE FROM nodes WHERE ino = ?`, int64(ino))
		} else {
			_, err = put.Exec(int64(ino), data)
		}
		if err != nil {
			return err
		}
	}
	for k, v := range meta {
		if _, err := tx.Exec(`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, k, v); err != nil {
			return err
		}
	}
	for cid, list := range blocks {
		if _, err := tx.Exec(`INSERT INTO manifests (cid, blocks) VALUES (?, ?) ON CONFLICT DO NOTHING`, cid, strings.Join(list, " ")); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (j *journal) close() error {
	j.mu.Lock()
	j.closed = true
	j.mu.Unlock()
	j.cond.Broadcast()
	<-j.done
	err := j.err
	return errors.Join(err, j.db.Close())
}

func diskErr(err error) error {
	var failure *sqlite.Error
	if errors.As(err, &failure) {
		if failure.Code()&0xff == sqlite3.SQLITE_FULL || failure.Code() == sqlite3.SQLITE_IOERR_SHMSIZE {
			return syscall.ENOSPC
		}
		return errors.Join(syscall.EIO, err)
	}
	return err
}

// abandon loses what is not on disk yet, as a crash would. Only tests use it.
func (j *journal) abandon() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.closed, j.crashed = true, true
	j.cond.Broadcast()
}
