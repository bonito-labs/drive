package store

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/bonito-labs/drive/internal/api"
)

const (
	uploadLife     = 7 * 24 * time.Hour  // how long a block waits for the commit that uses it
	keyLife        = 90 * 24 * time.Hour // how long a retry of a commit is recognised
	cleanEvery     = 24 * time.Hour
	emptyDraftLife = 30 * 24 * time.Hour
	cleanBatch     = 500
)

// Cleaned says what a clean-up removed.
type Cleaned struct {
	Blocks int
	Bytes  int64
}

const unused = `NOT EXISTS (SELECT 1 FROM uses u WHERE u.block = b.n) AND NOT EXISTS (SELECT 1 FROM uploads p WHERE p.hash = b.hash)`

// Clean removes blocks that no version of any file uses and nobody sent
// lately, and records that have run out. History is never touched.
func (s *Store) Clean(ctx context.Context) (Cleaned, error) {
	var total Cleaned
	now := s.cleanTime()
	for _, old := range []struct {
		text   string
		before time.Time
	}{
		{`DELETE FROM uploads WHERE (hash, drive, holder) IN (SELECT hash, drive, holder FROM uploads WHERE time < ? AND holder NOT IN (SELECT token FROM held) LIMIT ?)`, now.Add(-uploadLife)},
		{`DELETE FROM keys WHERE (drive, token, key) IN (SELECT drive, token, key FROM keys WHERE time < ? LIMIT ?)`, now.Add(-keyLife)},
		{`DELETE FROM deletes WHERE rowid IN (SELECT rowid FROM deletes WHERE time < ? LIMIT ?)`, now.Add(-api.HoldWindow)},
		{`DELETE FROM shared WHERE id IN (SELECT id FROM shared WHERE expires < ? LIMIT ?)`, now},
		{`DELETE FROM invites WHERE id IN (SELECT id FROM invites WHERE expires < ? LIMIT ?)`, now},
	} {
		for {
			var n int64
			if err := s.write(ctx, func(t *txn) error {
				var err error
				if n, err = t.run(old.text, old.before.UnixNano(), cleanBatch); err != nil {
					return err
				}
				return s.cleaned(t, n)
			}); err != nil {
				return total, err
			}
			if n < cleanBatch {
				break
			}
		}
	}
	if err := s.cleanTokens(ctx, now); err != nil {
		return total, err
	}
	if err := s.write(ctx, func(t *txn) error { // a draft that nothing was done in
		n, err := t.run(`UPDATE drives SET deleted = ? WHERE deleted IS NULL AND n IN (SELECT n FROM drafts f WHERE f.changed < ? AND NOT EXISTS (SELECT 1 FROM drafted d WHERE d.drive = f.n))`,
			now.UnixNano(), now.Add(-emptyDraftLife).UnixNano())
		if err != nil {
			return err
		}
		return s.cleaned(t, n)
	}); err != nil {
		return total, err
	}
	if err := s.purgeOld(ctx, now); err != nil {
		return total, err
	}
	if err := s.dropUnused(ctx, &total); err != nil {
		return total, err
	}
	if b := s.shared(); b != nil {
		if err := errors.Join(b.forget(ctx), b.sweep(ctx, now, &total)); err != nil {
			return total, err
		}
		return total, s.shrink(ctx, false)
	}
	// A crash between forgetting a block and removing it leaves one nobody knows.
	if err := s.blobs.List(ctx, func(hash string, size int64) error {
		defer s.stripe(hash)()
		if known, err := s.knows(ctx, hash); err != nil || known {
			return err
		}
		gone, err := s.removeUnused(ctx, hash)
		if gone {
			total.Blocks++
			total.Bytes += size
		}
		return err
	}); err != nil {
		return total, err
	}
	return total, s.shrink(ctx, false)
}

// block is the record of one.
type block struct {
	n, size int64
	hash    string
}

// dropUnused removes every block that nothing holds.
func (s *Store) dropUnused(ctx context.Context, total *Cleaned) error {
	for after := int64(0); ; {
		var found []block
		if err := s.read(ctx, func(q *conn) error {
			return q.each(`SELECT n, hash, size FROM blocks b WHERE n > ? AND `+unused+` ORDER BY n LIMIT ?`, []any{after, 20 * cleanBatch}, func(rows *sql.Rows) (bool, error) {
				var b block
				var hash []byte
				err := rows.Scan(&b.n, &hash, &b.size)
				b.hash = hex.EncodeToString(hash)
				found = append(found, b)
				return true, err
			})
		}); err != nil {
			return err
		}
		if len(found) == 0 {
			return nil
		}
		after = found[len(found)-1].n
		if err := s.drop(ctx, found, total); err != nil {
			return err
		}
	}
}

// drop removes these blocks, except those that someone uses by now.
func (s *Store) drop(ctx context.Context, blocks []block, total *Cleaned) error {
	var small, large []block
	for _, b := range blocks {
		if b.size <= api.MaxInline {
			small = append(small, b)
		} else {
			large = append(large, b)
		}
	}
	for some := range slices.Chunk(small, cleanBatch) {
		var gone Cleaned
		if err := s.write(ctx, func(t *txn) error {
			gone = Cleaned{}
			for _, b := range some {
				n, err := t.run(`DELETE FROM blocks AS b WHERE n = ? AND `+unused, b.n)
				if err != nil {
					return err
				}
				if n == 0 {
					continue
				}
				if err := t.exec(`DELETE FROM small WHERE block = ?`, b.n); err != nil {
					return err
				}
				if err := t.found(b.hash); err != nil {
					return err
				}
				gone.Blocks++
				gone.Bytes += b.size
			}
			return s.cleaned(t, int64(gone.Blocks))
		}); err != nil {
			return err
		}
		total.Blocks += gone.Blocks
		total.Bytes += gone.Bytes
	}
	if b := s.shared(); b != nil {
		return b.drop(ctx, large, total)
	}
	// Side by side they share the syncs of the database.
	group, inner := errgroup.WithContext(ctx)
	group.SetLimit(32)
	var count, bytes atomic.Int64
	for _, b := range large {
		group.Go(func() error {
			gone, err := s.dropBlock(inner, b.hash)
			if gone {
				count.Add(1)
				bytes.Add(b.size)
			}
			return err
		})
	}
	err := group.Wait()
	total.Blocks += int(count.Load())
	total.Bytes += bytes.Load()
	return err
}

// shrink gives the room that is free inside the database back to the disk. New
// files would use it as well, so without all it only does so when there is much.
func (s *Store) shrink(ctx context.Context, all bool) error {
	const step = 1024
	for {
		var free, left, pages int64
		if err := s.write(ctx, func(t *txn) error {
			if _, err := t.get(`PRAGMA freelist_count`, nil, &free); err != nil {
				return err
			}
			if _, err := t.get(`PRAGMA page_count`, nil, &pages); err != nil {
				return err
			}
			if free < step/8 || !all && (free < 4*step || free < pages/8) {
				left = free
				return nil
			}
			if err := t.each(fmt.Sprintf(`PRAGMA incremental_vacuum(%d)`, step), nil, func(*sql.Rows) (bool, error) { return true, nil }); err != nil {
				return err
			}
			// The pragma changes no rows, by which a followed database tells that
			// it was written and its log has to be read.
			if err := t.exec(countBatch); err != nil {
				return err
			}
			_, err := t.get(`PRAGMA freelist_count`, nil, &left)
			return err
		}); err != nil || left >= free {
			return err
		}
	}
}

func (s *Store) knows(ctx context.Context, hash string) (bool, error) {
	var one int
	known := false
	err := s.read(ctx, func(q *conn) error {
		var err error
		known, err = q.get(`SELECT 1 FROM blocks WHERE hash = ?`, []any{raw(hash)}, &one)
		return err
	})
	return known, err
}

// dropBlock removes a block if it is still unused. The stripe keeps someone who
// sends the same block now waiting until cleanup has finished with the file.
func (s *Store) dropBlock(ctx context.Context, hash string) (bool, error) {
	defer s.stripe(hash)()
	var n int64
	err := s.write(ctx, func(t *txn) error {
		n = 0 // it may run again
		var err error
		var block int64
		if ok, err := t.get(`SELECT n FROM blocks b WHERE hash = ? AND `+unused, []any{raw(hash)}, &block); err != nil || !ok {
			return err
		}
		if err = t.exec(`DELETE FROM small WHERE block = ?`, block); err != nil {
			return err
		}
		if err = t.found(hash); err != nil {
			return err
		}
		n, err = t.run(`DELETE FROM blocks WHERE n = ?`, block)
		return err
	})
	if err != nil || n == 0 {
		return false, err
	}
	return s.removeUnused(ctx, hash)
}

// Windows cannot remove an open file. Leave it for a later sweep, which
// checks under the stripe whether someone has sent the block again.
func (s *Store) removeUnused(ctx context.Context, hash string) (bool, error) {
	if d, ok := s.blobs.(*Disk); ok {
		gone, err := d.remove(ctx, hash)
		if sharingViolation(err) {
			return false, nil
		}
		return gone, err
	}
	err := s.blobs.Delete(ctx, hash)
	return err == nil, err
}

// cleanTokens forgets tokens a week after they ended.
func (s *Store) cleanTokens(ctx context.Context, now time.Time) error {
	return s.write(ctx, func(t *txn) error {
		var ended []string
		if err := t.each(`SELECT id FROM tokens WHERE expires < ? AND NOT EXISTS (SELECT 1 FROM held h WHERE h.token = tokens.id)`, []any{now.Add(-7 * 24 * time.Hour).UnixNano()}, func(rows *sql.Rows) (bool, error) {
			var id string
			err := rows.Scan(&id)
			ended = append(ended, id)
			return true, err
		}); err != nil {
			return err
		}
		for _, id := range ended {
			if _, err := t.endToken(id, api.DeviceToken); err != nil {
				return err
			}
		}
		return s.cleaned(t, int64(len(ended)))
	})
}

func (s *Store) cleaner() {
	first, every := time.Minute, cleanEvery
	var shared *sharedBlocks
	if s.opt.Shared != nil { // not all computers at the same moment
		shared = s.shared()
		first, every = 10*time.Minute+anyTime(50*time.Minute), sharedClean
	}
	timer := time.NewTimer(first)
	defer timer.Stop()
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	go func() {
		select {
		case <-s.closing:
			cancel()
		case <-ctx.Done():
		}
	}()
	asked := time.NewTicker(2 * time.Second)
	defer asked.Stop()
	for {
		select {
		case <-timer.C:
		case <-asked.C:
			asked.Reset(2 * time.Second)
			if shared != nil {
				shared.cache.trim()
			}
			if done, err := s.freeWhenAsked(ctx); err != nil && ctx.Err() == nil {
				s.log.Error("freeing space failed", "error", err)
				asked.Reset(time.Minute)
			} else if done.Blocks > 0 {
				s.log.Info("freed space", "blocks", done.Blocks, "bytes", done.Bytes)
			}
			continue
		case <-s.closing:
			return
		}
		if shared != nil {
			if err := shared.mend(ctx); err != nil && ctx.Err() == nil {
				s.log.Error("large files that the storage lacks could not be sent again", "error", err)
			}
			if turn, err := shared.turn(ctx); err != nil || !turn {
				if err = errors.Join(err, shared.forget(ctx)); err != nil && ctx.Err() == nil {
					s.log.Error("cleaning up failed", "error", err)
				}
				timer.Reset(every)
				continue
			}
		}
		if done, err := s.Clean(ctx); err != nil && ctx.Err() == nil {
			s.log.Error("cleaning up failed", "error", err)
		} else if done.Blocks > 0 {
			s.log.Info("cleaned up", "blocks", done.Blocks, "bytes", done.Bytes)
		}
		timer.Reset(every)
	}
}

// freeing in meta asks the running server to free what a purge by another process left.
const freeing = "free"

func (s *Store) freeWhenAsked(ctx context.Context) (Cleaned, error) {
	var total Cleaned
	var value int64
	asked := false
	if err := s.read(ctx, func(q *conn) (err error) {
		asked, err = q.get(`SELECT value FROM meta WHERE key = ?`, []any{freeing}, &value)
		return err
	}); err != nil || !asked {
		return total, err
	}
	total, err := s.free(ctx)
	if err != nil {
		return total, err
	}
	// Another purge that asked meanwhile counted it up.
	return total, s.write(ctx, func(t *txn) error { return t.exec(`DELETE FROM meta WHERE key = ? AND value = ?`, freeing, value) })
}

// free removes what nothing holds and gives the room back to the disk. Only the
// process that serves the data may, since it alone knows which blocks arrive.
func (s *Store) free(ctx context.Context) (Cleaned, error) {
	var total Cleaned
	if err := s.dropUnused(ctx, &total); err != nil {
		return total, err
	}
	return total, s.shrink(ctx, true)
}

// Purge removes a deleted drive with its whole history, and every block that no
// other drive uses. later says that the running server is freeing those now.
func (s *Store) Purge(ctx context.Context, drive string) (freed Cleaned, later bool, err error) {
	if err := s.purge(ctx, drive); err != nil {
		return freed, false, err
	}
	// Any computer that shares the data may free it.
	if s.lock == nil && s.shared() == nil {
		lock, err := lockFile(filepath.Join(s.dir, "lock"))
		if lockBusy(err) {
			return freed, true, s.write(ctx, func(t *txn) error {
				return t.exec(`INSERT INTO meta (key, value) VALUES (?, 1) ON CONFLICT DO UPDATE SET value = value + 1`, freeing)
			})
		} else if err != nil {
			return freed, false, err
		}
		defer lock.Close()
	}
	freed, err = s.free(ctx)
	return freed, false, err
}

func (s *Store) purge(ctx context.Context, drive string) error {
	var n int64
	if err := s.write(ctx, func(t *txn) error {
		var deleted sql.NullInt64
		if ok, err := t.get(`SELECT n, deleted FROM drives WHERE id = ?`, []any{drive}, &n, &deleted); err != nil {
			return err
		} else if !ok {
			return api.Errorf(api.CodeNotFound, "There is no drive with the id %s.", drive)
		}
		if !deleted.Valid {
			return api.Errorf(api.CodeInvalid, "This drive is still in use. Delete it first, then purge it.")
		}
		return t.exec(`UPDATE drives SET deleted = ? WHERE n = ?`, purging, n)
	}); err != nil {
		return err
	}
	var drafts []string // they need its history
	if err := s.write(ctx, func(t *txn) error {
		drafts = nil // it may run again
		return t.each(`UPDATE drives SET deleted = COALESCE(deleted, 2) WHERE n IN (SELECT n FROM drafts WHERE parent = ?) RETURNING id`, []any{n}, func(rows *sql.Rows) (bool, error) {
			var id string
			err := rows.Scan(&id)
			drafts = append(drafts, id)
			return true, err
		})
	}); err != nil {
		return err
	}
	for _, draft := range drafts {
		if err := s.purge(ctx, draft); err != nil {
			return err
		}
	}
	for _, table := range []struct{ name, key string }{
		{"changes", "drive, seq, n"}, {"commits", "drive, seq"}, {"keys", "drive, token, key"}, {"uses", "block, drive, id"}, {"uploads", "hash, drive, holder"},
		{"held", "hold, n"}, {"holds", "id"}, {"held_files", "hold, id"}, {"deletes", "rowid"}, {"grants", "token, drive"}, {"members", "drive, user"}, {"invites", "id"}, {"shared", "id"}, {"drafted", "drive, id"}, {"conflicts", "drive, id"}, {"latest", "drive, folder"},
	} {
		for more := true; more; {
			if err := s.write(ctx, func(t *txn) error {
				gone, err := t.run(`DELETE FROM `+table.name+` WHERE (`+table.key+`) IN (SELECT `+table.key+` FROM `+table.name+` WHERE drive = ? LIMIT 5000)`, n)
				more = gone == 5000
				return err
			}); err != nil {
				return err
			}
		}
	}
	return s.write(ctx, func(t *txn) error {
		if err := t.exec(`DELETE FROM drafts WHERE n = ?`, n); err != nil {
			return err
		}
		return t.exec(`DELETE FROM drives WHERE n = ?`, n)
	})
}
