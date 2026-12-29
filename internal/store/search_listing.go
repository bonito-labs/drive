package store

import (
	"context"
	"database/sql"
	"encoding/hex"
	"slices"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/search"
)

// Only the whole drive used by source.listing can build the shared search table.
type searchDrive struct{ *Drive }

// SearchFiles reads the listing in one snapshot, without the commit and actor
// of every file. Drafts and older versions need the ordinary tree walk.
func (d searchDrive) SearchFiles(ctx context.Context, seq int64) ([]search.File, bool, error) {
	if d.n < 0 || d.by != nil {
		return nil, false, nil
	}
	var files []search.File
	ready := false
	err := d.view(ctx, func(a access) error {
		if a.seq != seq {
			return nil
		}
		var err error
		files, ready, err = a.tree.q.searchFiles(ctx, d.n, api.RootID, "", 0)
		return err
	})
	return files, ready, err
}

// A small search need not load every file in a drive. Count folders too,
// so a tree of empty folders cannot make the probe unbounded.
const smallSearchEntries = 128

// smallFolder reads the grant, folder and files together. Nothing is
// yielded until that snapshot is complete and its reader has been returned.
func (s source) smallFolder(ctx context.Context, folder string) ([]search.File, bool, error) {
	if s.d.n < 0 || s.d.s.index.TracksListing(s.listingKey()) {
		return nil, false, nil
	}
	var files []search.File
	ready := false
	err := s.d.view(ctx, func(a access) error {
		id, path, err := a.searchFolder(folder)
		if err != nil || path == "" {
			return err
		}
		files, ready, err = a.tree.q.searchFiles(ctx, s.d.n, id, path+"/", smallSearchEntries)
		return err
	})
	slices.SortFunc(files, func(a, b search.File) int { return strings.Compare(a.Path, b.Path) })
	return files, ready, err
}

// A file's stored path predates later moves or deletions of its ancestors.
// Follow only live children, as tree.walk does. On overflow discard the
// entire result so the caller can use the shared table instead.
func (q *conn) searchFiles(ctx context.Context, drive int64, id, prefix string, limit int) ([]search.File, bool, error) {
	var files []search.File
	type folder struct{ id, prefix string }
	pending := []folder{{id, prefix}}
	seen := 0
	for len(pending) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		i := len(pending) - 1
		parent := pending[i]
		pending = pending[:i]
		err := q.each(`SELECT c.id, c.name, c.kind, c.seq, c.size, c.cid
			FROM changes c INDEXED BY changes_name
			WHERE c.drive = ? AND c.parent = ? AND`+isLive, []any{drive, parent.id}, func(rows *sql.Rows) (bool, error) {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			seen++
			if limit > 0 && seen > limit {
				return false, nil
			}
			var f search.File
			var kind string
			var cid sql.RawBytes
			if err := rows.Scan(&f.ID, &f.Path, &kind, &f.Rev, &f.Size, &cid); err != nil {
				return false, err
			}
			switch api.Kind(kind) {
			case api.Folder:
				pending = append(pending, folder{f.ID, parent.prefix + f.Path + "/"})
			case api.File:
				f.Path = parent.prefix + f.Path
				f.CID = hex.EncodeToString(cid)
				files = append(files, f)
			}
			return true, nil
		})
		if err != nil {
			return nil, false, err
		}
		if limit > 0 && seen > limit {
			return nil, false, nil
		}
	}
	return files, true, nil
}
