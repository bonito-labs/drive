package store

import (
	"context"
	"database/sql"
	"path"
	"slices"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

// RecentFile is a link to a live file and the last change to that file itself.
type RecentFile struct {
	ID    string    `json:"id"`
	Path  string    `json:"path"`
	Actor api.Actor `json:"actor"`
	Time  time.Time `json:"time"`
}

const recentCount = 12

// RecentFiles answers a small preview in one snapshot. History would send
// whole commits, including old paths and deleted files, for a single row.
// With folderID, only answer for the folder the caller actually opened.
func (d *Drive) RecentFiles(ctx context.Context, folder, folderID string) ([]RecentFile, error) {
	d.s.touch()
	if folder != "" {
		var err error
		if folder, err = names.Clean(folder); err != nil {
			return nil, err
		}
	}
	var files []RecentFile
	err := d.view(ctx, func(a access) error {
		id, within, err := a.searchFolder(folder)
		// A move can beat the live feed. Never show a replacement folder's
		// files in the original preview, even if it has exactly the same name.
		if folderID != "" && api.CodeOf(err) == api.CodeNotFound {
			return nil
		}
		if err != nil {
			return err
		}
		if folderID != "" && (id != folderID || within != folder) {
			return nil
		}
		q := a.tree.q
		high := a.seq
		if id != "" && d.n > 0 {
			// Skip later activity elsewhere. A folder keeps its id across moves.
			if _, err := q.get(`SELECT seq FROM latest WHERE drive = ? AND folder = ?`, []any{d.n, id}, &high); err != nil {
				return err
			}
		}
		spans, err := q.spans(d.n, 0, high)
		if err != nil {
			return err
		}
		left := maxScan
		for _, part := range slices.Backward(spans) {
			if left == 0 || len(files) == recentCount {
				break
			}
			more, scanned, err := a.recentIn(ctx, part, within, recentCount-len(files), left)
			if err != nil {
				return err
			}
			files = append(files, more...)
			left -= scanned
		}
		return ctx.Err()
	})
	return files, err
}

func (a access) recentIn(ctx context.Context, part span, within string, want, limit int) ([]RecentFile, int, error) {
	var files []RecentFile
	scanned := 0
	// A whole folder may have moved or disappeared without a single edit
	// to its files. Resolve its current location once for all the siblings.
	type parentPath struct {
		path   string
		inside bool
	}
	parents := make(map[string]parentPath)
	// Changes from one commit are contiguous within this span.
	lastSeq := part.after
	var lastTime time.Time
	q := a.tree.q
	err := q.each(`SELECT id, parent, seq, kind = 'file' AND deleted = 0 AND until > ?
		FROM changes WHERE drive = ? AND seq > ? AND seq <= ? ORDER BY seq DESC, n DESC LIMIT ?`,
		[]any{part.upTo, part.drive, part.after, part.upTo, limit}, func(rows *sql.Rows) (bool, error) {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			scanned++
			var id, parent string
			var seq int64
			var live bool
			if err := rows.Scan(&id, &parent, &seq, &live); err != nil {
				return false, err
			}
			if !live {
				return true, nil
			}
			dir, known := parents[parent]
			if !known {
				p, alive, err := a.tree.path(parent)
				if err != nil {
					return false, err
				}
				dir = parentPath{p, alive && names.Within(p, within)}
				parents[parent] = dir
			}
			if !dir.inside {
				return true, nil
			}
			n, ok, err := a.tree.node(id)
			if err != nil || !ok || n.Rev != seq { // the draft may supersede a row from its base
				return true, err
			}
			if a.folder != "" {
				then, _, err := q.tree(a.tree.drive, seq).path(id)
				if err != nil {
					return false, err
				}
				if saw, err := a.saw(then, seq); err != nil || !saw {
					return true, err
				}
			}
			if seq != lastSeq {
				var at int64
				if _, err := q.get(`SELECT time FROM commits WHERE drive = ? AND seq = ?`, []any{part.drive, seq}, &at); err != nil {
					return false, err
				}
				lastSeq, lastTime = seq, time.Unix(0, at).UTC()
			}
			files = append(files, RecentFile{id, path.Join(dir.path, n.Name), n.Actor, lastTime})
			return len(files) < want, nil
		})
	return files, scanned, err
}
