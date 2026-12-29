package store

import (
	"context"
	"database/sql"
	"encoding/hex"

	"github.com/bonito-labs/drive/internal/api"
)

// A block in lost is recorded but its data is gone, which a restore of a damaged
// backup finds out. It counts as missing until someone sends it again.

func (q *conn) lost(hash string) (bool, error) {
	var one int
	return q.get(`SELECT 1 FROM lost WHERE hash = ?`, []any{raw(hash)}, &one)
}

func (q *conn) has(hash string) (bool, error) {
	var one int
	return q.get(`SELECT 1 FROM blocks WHERE hash = ?`, []any{raw(hash)}, &one)
}

// found is for a block whose data was just stored, or whose record goes.
func (t *txn) found(hash string) error {
	return t.exec(`DELETE FROM lost WHERE hash = ?`, raw(hash))
}

func (s *Store) isLost(ctx context.Context, hash string) (lost bool, err error) {
	err = s.read(ctx, func(q *conn) error {
		lost, err = q.lost(hash)
		return err
	})
	return lost, err
}

// damagedSmall finds the blocks kept in a database that are needed and whose
// data is not there or wrong. The value says that a file uses the block.
func damagedSmall(ctx context.Context, name string) (map[string]bool, error) {
	db, err := sql.Open("sqlite", databaseURL(name))
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT b.hash, s.data, EXISTS (SELECT 1 FROM uses u WHERE u.block = b.n) AS used
		FROM blocks b LEFT JOIN small s ON s.block = b.n
		WHERE b.size <= ? AND (used OR EXISTS (SELECT 1 FROM uploads p WHERE p.hash = b.hash))`, api.MaxInline)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	bad := map[string]bool{}
	for rows.Next() {
		var hash, data []byte
		var used bool
		if err := rows.Scan(&hash, &data, &used); err != nil {
			return nil, err
		}
		if name := hex.EncodeToString(hash); api.HashBlock(data) != name || data == nil {
			bad[name] = used
		}
	}
	return bad, rows.Err()
}
