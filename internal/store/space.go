package store

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// spare remembers for a moment whether the disk has room.
type spare struct {
	mu   sync.Mutex
	at   time.Time
	full bool
}

// room refuses new content while the disk is nearly full. What is left is for
// the database, which needs some of it to delete things.
func (s *Store) room() error {
	s.spare.mu.Lock()
	defer s.spare.mu.Unlock()
	if time.Since(s.spare.at) > time.Second {
		s.spare.at = time.Now()
		free, size, err := diskSpace(s.dir)
		s.spare.full = err == nil && free < lowSpace(size)
	}
	if s.spare.full {
		return api.Errorf(api.CodeFull, "The server's disk is full, so it takes no new content. Free some space there, then try again.")
	}
	return nil
}

// lowSpace is how much of a disk new content leaves free.
func lowSpace(size uint64) uint64 { return min(1<<30, size/20) }

// grow counts new content of a drive, and refuses it when that is too much.
// unseen has to fit as well but is not counted. Without numbers, a refusal says
// nothing about the drive.
func (t *txn) grow(drive, by, unseen int64, numbers bool) error {
	if by+unseen == 0 {
		return nil
	}
	if err := t.fits(drive, by+unseen, numbers); err != nil {
		return err
	}
	return t.exec(`UPDATE drives SET bytes = bytes + ? WHERE n = ?`, by, drive)
}

func (q *conn) fits(drive, more int64, numbers bool) error {
	var used, quota, waits int64
	if _, err := q.get(`SELECT bytes, quota FROM drives WHERE n = ?`, []any{drive}, &used, &quota); err != nil {
		return err
	}
	main := drive
	if drive < 0 { // what is only in drafts counts too
		f, err := q.fork(drive)
		if err != nil {
			return err
		}
		main = f.parent
		if _, err := q.get(`SELECT bytes + (SELECT SUM(d.bytes) FROM drafts f JOIN drives d ON d.n = f.n WHERE f.parent = p.n), quota FROM drives p WHERE n = ?`, []any{main}, &used, &quota); err != nil {
			return err
		}
	}
	if quota <= 0 {
		return nil
	}
	// And what waits for a person, or it would take room that nobody counts.
	if _, err := q.get(`SELECT COALESCE(SUM(bytes), 0) FROM holds WHERE drive = ?`, []any{main}, &waits); err != nil {
		return err
	}
	if used+waits+more <= quota {
		return nil
	}
	if !numbers {
		return api.Errorf(api.CodeFull, "This drive is full. Ask whoever runs the server for more.")
	}
	return api.Errorf(api.CodeFull, "This drive is full. With earlier versions, drafts and what waits it holds %s of %s. Ask whoever runs the server for more.", Size(used+waits), Size(quota))
}

// Size writes a number of bytes for people.
func Size(n int64) string {
	if n < 1000 {
		return fmt.Sprintf("%d B", n)
	}
	size, unit := float64(n), 0
	for ; size >= 999.95 && unit < 5; unit++ {
		size /= 1000
	}
	return fmt.Sprintf("%.1f %cB", size, " kMGTP"[unit])
}

// SetQuota limits how much a drive can hold with its history. 0 lifts the limit.
func (s *Store) SetQuota(ctx context.Context, drive string, bytes int64) error {
	return s.write(ctx, func(t *txn) error {
		n, err := t.run(`UPDATE drives SET quota = ? WHERE id = ?`, bytes, drive)
		if err == nil && n == 0 {
			return api.Errorf(api.CodeNotFound, "There is no drive with the id %s.", drive)
		}
		return err
	})
}
