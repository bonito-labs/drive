package store

import (
	"context"
	"database/sql"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

// FolderPage is one page of immediate destinations from the same drive snapshot.
type FolderPage struct {
	ID      string         `json:"id,omitempty"`
	Seq     int64          `json:"seq"`
	Entries []FolderChoice `json:"entries"`
	Cursor  string         `json:"cursor,omitempty"`
}

type FolderChoice struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Path string `json:"path"`
}

// Folders refuses to step into a new folder at a path the caller already picked.
func (d *Drive) Folders(ctx context.Context, folder, expected, cursor string, limit int) (FolderPage, error) {
	d.s.touch()
	if folder != "" {
		var err error
		if folder, err = names.Clean(folder); err != nil {
			return FolderPage{}, err
		}
	}
	page := FolderPage{Entries: []FolderChoice{}}
	err := d.view(ctx, func(a access) error {
		id, within, err := a.searchFolder(folder)
		if err != nil {
			return err
		}
		page.Seq = a.seq
		if folder == "" {
			page.ID = api.RootID
		} else if within == folder {
			page.ID = id
		}
		if expected != "" && page.ID != expected {
			return api.Errorf(api.CodeStale, "This folder changed. Choose a folder again.")
		}

		limit = pageLimit(limit)
		prefix := ""
		if folder != "" {
			prefix = folder + "/"
		}
		scanned, last := 0, ""
		add := func(id, name string, isFolder bool) (bool, error) {
			if scanned == maxScan || isFolder && len(page.Entries) == limit {
				page.Cursor = prefix + last
				return false, ctx.Err()
			}
			scanned++
			last = name
			if isFolder {
				page.Entries = append(page.Entries, FolderChoice{ID: id, Name: name, Path: prefix + name})
			}
			return true, ctx.Err()
		}
		// The ordinary walker already merges a draft with its base and handles
		// an ancestor where only a single granted child may be listed.
		after, inside := strings.CutPrefix(cursor, prefix)
		if within != folder || a.tree.under != nil || a.tree.seq != forever || cursor != "" && !inside {
			return a.tree.list(a.path, api.ListOptions{Folder: folder, Cursor: cursor}, func(n node) (bool, error) {
				return add(n.ID, n.Name, n.Kind == api.Folder)
			})
		}
		// Stop at the usual scan bound even when every child is a file.
		// Keep each name for the cursor, but decode IDs only for destinations.
		var child sql.NullString
		var name string
		return a.tree.q.each(`SELECT CASE WHEN c.kind = 'folder' THEN c.id END, c.name FROM changes c INDEXED BY changes_name
			WHERE c.drive = ? AND c.parent = ? AND c.name > ? AND`+isLive+`ORDER BY c.name LIMIT ?`,
			[]any{a.tree.drive, page.ID, after, maxScan + 1}, func(rows *sql.Rows) (bool, error) {
				if err := rows.Scan(&child, &name); err != nil {
					return false, err
				}
				return add(child.String, name, child.Valid)
			})
	})
	return page, err
}
