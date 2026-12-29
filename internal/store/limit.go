package store

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// What a person adds is counted by the hour, and only while there is a limit.
const (
	uploadLimit = "upload_limit" // in meta: bytes a person may add in 24 hours
	countedFor  = 25             // hours, so that no 24 hours can hold more than the limit
)

// SetUploadLimit limits what one person can add in 24 hours. 0 lifts the limit.
func (s *Store) SetUploadLimit(ctx context.Context, bytes int64) error {
	return s.SetSetting(ctx, uploadLimit, strconv.FormatInt(bytes, 10))
}

func (q *conn) uploadLimit() (int64, error) {
	var value string
	if ok, err := q.get(`SELECT value FROM meta WHERE key = ?`, []any{uploadLimit}, &value); err != nil || !ok {
		return 0, err
	}
	return strconv.ParseInt(value, 10, 64)
}

// allows refuses more bytes from a person who may not add that many now.
func (q *conn) allows(user string, more int64, now time.Time) error {
	if user == "" || more == 0 {
		return nil
	}
	limit, err := q.uploadLimit()
	if err != nil || limit == 0 {
		return err
	}
	type hour struct{ n, bytes int64 }
	var hours []hour
	var used int64
	if err := q.each(`SELECT hour, bytes FROM added WHERE user = ? AND hour > ? ORDER BY hour`, []any{user, now.Unix()/3600 - countedFor}, func(rows *sql.Rows) (bool, error) {
		var h hour
		err := rows.Scan(&h.n, &h.bytes)
		hours, used = append(hours, h), used+h.bytes
		return true, err
	}); err != nil {
		return err
	}
	if used+more <= limit {
		return nil
	}
	left := used
	for _, h := range hours {
		if left -= h.bytes; left+more <= limit {
			return api.Errorf(api.CodeFull, "You can add %s in 24 hours on this server, and you have added %s. There is room for this again in %s.",
				Size(limit), Size(used), about(time.Unix((h.n+countedFor)*3600, 0).Sub(now)))
		}
	}
	return api.Errorf(api.CodeFull, "You can add %s in 24 hours on this server, and this is more at once. Ask whoever runs the server for more.", Size(limit))
}

func about(wait time.Duration) string {
	switch minutes := int64((wait + time.Minute - 1) / time.Minute); {
	case minutes <= 1:
		return "a minute"
	case minutes < 120:
		return fmt.Sprintf("%d minutes", minutes)
	default:
		return fmt.Sprintf("%d hours", (minutes+59)/60)
	}
}

// spend counts bytes that a person added. With enforce it refuses too many.
func (t *txn) spend(user string, bytes int64, now time.Time, enforce bool) error {
	if user == "" || bytes == 0 {
		return nil
	}
	if limit, err := t.uploadLimit(); err != nil || limit == 0 {
		return err
	}
	if enforce {
		if err := t.allows(user, bytes, now); err != nil {
			return err
		}
	}
	hour := now.Unix() / 3600
	if err := t.exec(`DELETE FROM added WHERE user = ? AND hour <= ?`, user, hour-countedFor); err != nil {
		return err
	}
	return t.exec(`INSERT INTO added (user, hour, bytes) VALUES (?, ?, ?) ON CONFLICT (user, hour) DO UPDATE SET bytes = bytes + excluded.bytes`, user, hour, bytes)
}

// spendInline counts what a commit brought with it that its caller did not have
// yet. A commit that waited was counted when it was set aside.
func (c *commit) spendInline() error {
	if c.settling != nil || len(c.inline) == 0 {
		return nil
	}
	if limit, err := c.t.uploadLimit(); err != nil || limit == 0 {
		return err
	}
	var more int64
	for hash, size := range c.inline {
		if known, err := c.scope.knows(c.holder, hash); err != nil {
			return err
		} else if !known {
			more += int64(size)
		}
	}
	return c.t.spend(c.actor.User, more, c.now, true)
}

// knows reports whether the caller had a block already: it sent it or can see
// it. Nothing else may decide what adding it costs, or the cost would tell what
// others stored.
func (sc *scope) knows(holder, hash string) (bool, error) {
	if ok, err := sc.holds(holder, hash); err != nil || ok || sc.folder != "" {
		return ok, err
	}
	// A person's own sign-in sees all that the person sent and all their drives.
	var one int
	return sc.t.q.get(`SELECT 1 FROM tokens t WHERE t.id = ?1 AND t.scoped = 0 AND t.kind = ?3 AND (
		EXISTS (SELECT 1 FROM uploads p JOIN tokens o ON o.id = p.holder WHERE p.hash = ?2 AND o.user = t.user)
		OR EXISTS (SELECT 1 FROM blocks b JOIN uses u ON u.block = b.n JOIN drives d ON d.n = u.drive AND d.deleted IS NULL
			JOIN members m ON m.drive = d.n AND m.user = t.user WHERE b.hash = ?2))`, []any{holder, raw(hash), api.DeviceToken}, &one)
}
