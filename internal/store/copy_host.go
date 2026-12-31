package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// A follower's secret is kept apart from tokens, as it may do nothing but copy.
const (
	copyCodes    = "copy:code:"
	copyKeys     = "copy:key:"
	CopyCodeLife = 15 * time.Minute
	maxCopyKeys  = 32
)

// CopyKey is one server that may follow this one.
type CopyKey struct {
	ID      string     `json:"id"`
	Name    string     `json:"name"`
	Created time.Time  `json:"created"`
	Used    *time.Time `json:"used,omitempty"`
}

type copyKeyRow struct {
	CopyKey
	Hash []byte `json:"hash"`
}

func badCopyKey() error {
	return api.Errorf(api.CodeUnauthorized, "This server does not accept that copy. It was removed, or the line was used or is too old. Run bonito follow add there for a new one.")
}

func (q *conn) copyRows(prefix string, fn func(key string, value []byte) error) error {
	return q.each(`SELECT key, value FROM meta WHERE key >= ? AND key < ?`, []any{prefix, prefix + "\xff"}, func(rows *sql.Rows) (bool, error) {
		var key string
		var value []byte
		if err := rows.Scan(&key, &value); err != nil {
			return false, err
		}
		return true, fn(strings.TrimPrefix(key, prefix), value)
	})
}

// NewCopyCode makes a code that lets one server follow this one, once.
func (s *Store) NewCopyCode(ctx context.Context) (code string, expires time.Time, err error) {
	if s.sh != nil {
		return "", expires, noCopies()
	}
	code, hash := newSecret("")
	now := s.now().UTC()
	expires = now.Add(CopyCodeLife)
	err = s.write(ctx, func(t *txn) error {
		var old []string
		if err := t.copyRows(copyCodes, func(key string, value []byte) error {
			var until time.Time
			if json.Unmarshal(value, &until) != nil || !now.Before(until) {
				old = append(old, key)
			}
			return nil
		}); err != nil {
			return err
		}
		for _, key := range old {
			if err := t.exec(`DELETE FROM meta WHERE key = ?`, copyCodes+key); err != nil {
				return err
			}
		}
		value, err := json.Marshal(expires)
		if err != nil {
			return err
		}
		return t.exec(`INSERT INTO meta (key, value) VALUES (?, ?)`, copyCodes+hex.EncodeToString(hash), value)
	})
	return code, expires, err
}

// RedeemCopyCode spends a code on the secret of a follower called name.
func (s *Store) RedeemCopyCode(ctx context.Context, code, name string) (id, secret string, err error) {
	if s.sh != nil {
		return "", "", noCopies()
	}
	name, err = cleanLabel("A follower", name)
	if err != nil {
		return "", "", err
	}
	secret, hash := newSecret("bcp_")
	id = newID("cpy")
	now := s.now().UTC()
	err = s.write(ctx, func(t *txn) error {
		var value []byte
		var until time.Time
		key := copyCodes + hex.EncodeToString(hashSecret(code))
		found, err := t.get(`SELECT value FROM meta WHERE key = ?`, []any{key}, &value)
		if err != nil {
			return err
		}
		if !found || json.Unmarshal(value, &until) != nil || !now.Before(until) {
			return badCopyKey()
		}
		n := 0
		if err := t.copyRows(copyKeys, func(string, []byte) error { n++; return nil }); err != nil {
			return err
		}
		if n >= maxCopyKeys {
			return api.Errorf(api.CodeRateLimited, "This server has %d followers already. Remove one with bonito follow remove.", n)
		}
		if err := t.exec(`DELETE FROM meta WHERE key = ?`, key); err != nil {
			return err
		}
		row, err := json.Marshal(copyKeyRow{CopyKey{ID: id, Name: name, Created: now}, hash})
		if err != nil {
			return err
		}
		return t.exec(`INSERT INTO meta (key, value) VALUES (?, ?)`, copyKeys+id, row)
	})
	if err != nil {
		return "", "", err
	}
	return id, secret, nil
}

// CopyFollower finds which follower a secret is.
func (s *Store) CopyFollower(ctx context.Context, secret string) (id string, err error) {
	hash := hashSecret(secret)
	err = s.read(ctx, func(q *conn) error {
		return q.copyRows(copyKeys, func(key string, value []byte) error {
			var row copyKeyRow
			if err := json.Unmarshal(value, &row); err != nil {
				return err
			}
			if bytes.Equal(row.Hash, hash) {
				id = key
			}
			return nil
		})
	})
	if err == nil && id == "" {
		err = badCopyKey()
	}
	return id, err
}

// CopyKeys lists the followers.
func (s *Store) CopyKeys(ctx context.Context) ([]CopyKey, error) {
	all := []CopyKey{}
	err := s.read(ctx, func(q *conn) error {
		return q.copyRows(copyKeys, func(_ string, value []byte) error {
			var row copyKeyRow
			err := json.Unmarshal(value, &row)
			all = append(all, row.CopyKey)
			return err
		})
	})
	return all, err
}

// CopyUsed notes that a follower is connected.
func (s *Store) CopyUsed(ctx context.Context, id string) error {
	now := s.now().UTC()
	return s.write(ctx, func(t *txn) error {
		return t.exec(`UPDATE meta SET value = json_set(CAST(value AS TEXT), '$.used', ?) WHERE key = ?`, now.Format(time.RFC3339Nano), copyKeys+id)
	})
}

// RemoveCopyKey ends what a follower may do.
func (s *Store) RemoveCopyKey(ctx context.Context, id string) error {
	return s.write(ctx, func(t *txn) error {
		n, err := t.run(`DELETE FROM meta WHERE key = ?`, copyKeys+id)
		if err == nil && n == 0 {
			err = api.Errorf(api.CodeNotFound, "There is no follower %s. Run bonito follow list.", id)
		}
		return err
	})
}

// BlocksAfter counts the large blocks a follower that got up to n lacks.
func (s *Store) BlocksAfter(ctx context.Context, n int64) (count int, err error) {
	err = s.read(ctx, func(q *conn) error {
		_, err := q.get(`SELECT COUNT(*) FROM blocks WHERE n > ? AND size > ?`, []any{n, api.MaxInline}, &count)
		return err
	})
	return count, err
}

// Fresh reports whether nothing would be lost by putting a copy here.
func (s *Store) Fresh(ctx context.Context) (fresh bool, err error) {
	err = s.read(ctx, func(q *conn) error {
		var users, commits int
		if _, err := q.get(`SELECT (SELECT COUNT(*) FROM users), EXISTS(SELECT 1 FROM commits)`, nil, &users, &commits); err != nil {
			return err
		}
		fresh = users <= 1 && commits == 0
		return nil
	})
	return fresh, err
}

// Came notes that a computer has been told where the server went.
func (s *Store) Came(ctx context.Context, secret string) error {
	return s.control(ctx, func(t *txn) error {
		return t.exec(`INSERT OR IGNORE INTO meta (key, value) SELECT 'came:' || id, '' FROM tokens WHERE hash = ?`, hashSecret(secret))
	})
}

// Waiting is a sign-in that has not asked since the server moved.
type Waiting struct {
	Label string        `json:"label"`
	Name  string        `json:"name"` // of the person
	Kind  api.TokenKind `json:"kind"`
	Used  *time.Time    `json:"used,omitempty"`
}

// NotCome lists the computers that do not know yet that the server moved.
// Browsers are left out: they are redirected and sign in again.
func (s *Store) NotCome(ctx context.Context) ([]Waiting, error) {
	all := []Waiting{}
	now := s.now().UnixNano()
	err := s.read(ctx, func(q *conn) error {
		return q.each(`SELECT t.label, u.name, t.kind, t.last_used FROM tokens t JOIN users u ON u.id = t.user
			WHERE t.kind <> ? AND (t.expires IS NULL OR t.expires > ?) AND t.id NOT IN (SELECT token FROM sessions)
			AND NOT EXISTS (SELECT 1 FROM meta WHERE key = 'came:' || t.id) ORDER BY t.last_used DESC`,
			[]any{api.SandboxToken, now}, func(rows *sql.Rows) (bool, error) {
				var w Waiting
				var used sql.NullInt64
				err := rows.Scan(&w.Label, &w.Name, &w.Kind, &used)
				if used.Valid {
					at := time.Unix(0, used.Int64).UTC()
					w.Used = &at
				}
				all = append(all, w)
				return true, err
			})
	})
	return all, err
}

// TakeBack is UndoMove. When the other server had taken over already, what it
// saved since is not here, so the numbers move past it like after a restore.
func TakeBack(ctx context.Context, dir string, led bool) error {
	if err := UndoMove(ctx, dir); err != nil || !led {
		return err
	}
	return stoppedFolder(ctx, dir, func(q *conn) error {
		if err := q.exec(`BEGIN IMMEDIATE`); err != nil {
			return err
		}
		err := q.exec(`UPDATE meta SET value = lower(hex(randomblob(8))) WHERE key = 'epoch'`)
		if err == nil {
			err = jump(q)
		}
		if err != nil {
			return errors.Join(err, q.exec(`ROLLBACK`))
		}
		return q.exec(`COMMIT`)
	})
}

// Follows reports whether a folder holds a copy, and what it has.
func Follows(dir string) (ReplicaState, bool) {
	var st followState
	data, err := os.ReadFile(filepath.Join(dir, followFile))
	if errors.Is(err, fs.ErrNotExist) {
		return ReplicaState{}, false
	}
	json.Unmarshal(data, &st)
	return ReplicaState{Whole: st.Whole, Epoch: st.Epoch, Count: st.Count, Last: st.Last, Pages: st.Pages, PageSize: st.PageSize,
		Missing: len(st.Missing), Refused: st.Refused, TakingOver: st.Take != nil}, true
}
