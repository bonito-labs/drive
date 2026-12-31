package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"math"
	"path/filepath"
	"slices"

	"github.com/bonito-labs/drive/internal/api"
)

// Missing names every file in a folder that no server uses of which some of
// the content is not there.
func Missing(ctx context.Context, dir string) ([]string, error) {
	disk, err := NewDisk(filepath.Join(dir, "blocks"))
	if err != nil {
		return nil, err
	}
	there := map[string]bool{}
	if err := disk.List(ctx, func(hash string, _ int64) error { there[hash] = true; return nil }); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", databaseURL(filepath.Join(dir, databaseFile)))
	if err != nil {
		return nil, err
	}
	defer db.Close()
	gone := map[string]bool{}
	err = eachLarge(ctx, db, `SELECT hash FROM blocks WHERE size > ?`, func(rows *sql.Rows) error {
		var hash []byte
		err := rows.Scan(&hash)
		if !there[hex.EncodeToString(hash)] {
			gone[string(hash)] = true
		}
		return err
	})
	if err != nil || len(gone) == 0 {
		return nil, err
	}
	found := map[string]bool{}
	err = eachLarge(ctx, db, `SELECT COALESCE(d.name, p.name, ''), d.n IS NULL, c.path, c.until, c.deleted, c.cid, t.blocks
		FROM changes c LEFT JOIN contents t ON t.cid = c.cid LEFT JOIN drives d ON d.n = c.drive
		LEFT JOIN drafts f ON f.n = c.drive LEFT JOIN drives p ON p.n = f.parent
		WHERE c.kind = 'file' AND c.size > ? AND c.until > c.seq`, func(rows *sql.Rows) error {
		var drive, path string
		var draft, deleted bool
		var until int64
		var cid, blocks []byte
		if err := rows.Scan(&drive, &draft, &path, &until, &deleted, &cid, &blocks); err != nil {
			return err
		}
		if blocks == nil {
			blocks = cid
		}
		for hash := range slices.Chunk(blocks, sha256.Size) {
			if !gone[string(hash)] {
				continue
			}
			name := drive + ":" + path
			switch {
			case draft:
				name += " (in a draft)"
			case until != math.MaxInt64:
				name += " (an earlier version)"
			case deleted:
				name += " (in the trash)"
			}
			found[name] = true
			break
		}
		return nil
	})
	names := make([]string, 0, len(found))
	for name := range found {
		names = append(names, name)
	}
	slices.Sort(names)
	return names, err
}

// eachLarge reads rows about what is too large for the database.
func eachLarge(ctx context.Context, db *sql.DB, query string, fn func(*sql.Rows) error) error {
	rows, err := db.QueryContext(ctx, query, api.MaxInline)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := fn(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}
