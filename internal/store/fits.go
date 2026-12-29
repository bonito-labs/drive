package store

import (
	"database/sql"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

// fits refuses a commit that would leave an entry at a longer path than a
// request can name. It looks at where things end up, not at the way there. What
// was too long before may stay or get shorter, but not come from a draft as new.
func (c *commit) fits(accepting bool) error {
	first, last := map[string]int{}, map[string]int{}
	for i, r := range c.log {
		if _, ok := first[r.n.ID]; !ok {
			first[r.n.ID] = i
		}
		last[r.n.ID] = i
	}
	check := pathCheck{tree: c.tree}
	before := *c.tree
	before.fresh, before.names = nil, nil
	for i, r := range c.log {
		id := r.n.ID
		if last[id] != i {
			continue
		}
		p, there, err := c.tree.path(id)
		if err != nil {
			return err
		}
		if !there {
			continue
		}
		_, known, err := before.node(id)
		if err != nil {
			return err
		}
		was := ""
		if !known && !accepting {
			was = c.log[first[id]].n.Path
		}
		if known {
			if was, _, err = before.last(id); err != nil {
				return err
			}
		}
		if len(p) <= len(was) {
			continue
		}
		long := len(p) > names.MaxPath
		if !long && known && r.n.Kind == api.Folder {
			if long, err = check.longBelow(id, len(p)); err != nil {
				return err
			}
		}
		if long {
			refusal := names.TooLong(r.n.Name)
			refusal.Op = r.by
			return refusal
		}
	}
	return nil
}

// A check lasts only for the final tree of one commit.
type pathCheck struct {
	*tree
	rows    int    // entries read by the walk and not yet matched by a search for parents
	after   string // the last parent that the search came to
	indexed bool   // the search is over, and folders has every folder with something in it
	folders map[string][]subfolder
}

type subfolder struct{ id, name string }

// A walk reads every file, a search of the name index only every parent in the
// drive. Neither is always the shorter one, so they take turns until one of them
// is done. Finding a parent costs about as much as reading four entries.
const (
	walkStep   = 64
	searchStep = walkStep / 4
)

// search looks for the next n parents. A folder with something in it must be
// one, no matter how many files it holds. It leaves out what the running commit
// changed, and what is not live.
func (t *pathCheck) search(n int) error {
	if t.folders == nil {
		t.folders = map[string][]subfolder{}
	}
	for ; n > 0; n-- {
		var id string
		ok, err := t.q.get(`SELECT c.parent FROM changes c INDEXED BY changes_name
			WHERE c.drive = ? AND c.parent > ? AND`+isLive+`ORDER BY c.parent LIMIT 1`, []any{t.drive, t.after}, &id)
		if err != nil {
			return err
		}
		if !ok {
			t.indexed = true
			return nil
		}
		t.after = id
		if _, changed := t.fresh[id]; changed || id == api.RootID {
			continue
		}
		var parent, name string
		ok, err = t.q.get(`SELECT c.parent, c.name FROM changes c INDEXED BY changes_now
			WHERE c.drive = ? AND c.id = ? AND`+isLive, []any{t.drive, id}, &parent, &name)
		if err != nil {
			return err
		}
		if ok {
			t.folders[parent] = append(t.folders[parent], subfolder{id, name})
		}
	}
	return nil
}

// inside returns the folders in a folder. It may leave out empty ones.
func (t *pathCheck) inside(folder string) ([]subfolder, error) {
	var folders []subfolder
	for after := ""; !t.indexed; {
		read := 0
		var id sql.NullString
		var name string
		err := t.q.each(`SELECT CASE WHEN c.kind = 'folder' THEN c.id END, c.name FROM changes c INDEXED BY changes_name
			WHERE c.drive = ? AND c.parent = ? AND c.name > ? AND`+isLive+`ORDER BY c.name LIMIT ?`,
			[]any{t.drive, folder, after, walkStep}, func(rows *sql.Rows) (bool, error) {
				if err := rows.Scan(&id, &name); err != nil {
					return false, err
				}
				read++
				if _, changed := t.fresh[id.String]; id.Valid && !changed {
					folders = append(folders, subfolder{id.String, name})
				}
				return true, nil
			})
		if err != nil {
			return nil, err
		}
		if t.rows += read; t.rows >= walkStep {
			t.rows -= walkStep
			if err := t.search(searchStep); err != nil {
				return nil, err
			}
		}
		if read < walkStep {
			return folders, nil
		}
		after = name
	}
	return t.folders[folder], nil
}

// longBelow reports whether a path below a folder is too long when that of the
// folder has size bytes. It leaves out what the running commit changed.
func (t *pathCheck) longBelow(folder string, size int) (bool, error) {
	if t.err != nil {
		return false, t.err
	}
	room := names.MaxPath - size - 1
	descend := func(folders []subfolder) (bool, error) {
		for _, f := range folders {
			if long, err := t.longBelow(f.id, size+1+len(f.name)); err != nil || long {
				return long, err
			}
		}
		return false, nil
	}
	// If even the longest single name fits, only a child with children matters.
	if room >= names.MaxName && t.under == nil && t.seq == forever {
		folders, err := t.inside(folder)
		if err != nil {
			return false, err
		}
		return descend(folders)
	}
	var folders []subfolder
	long := false
	look := func(text string, args ...any) error {
		if room < names.MaxName {
			text += ` AND (c.kind = 'folder' OR length(CAST(c.name AS BLOB)) > ?)`
			args = append(args, room)
		} else {
			text += ` AND c.kind = 'folder'`
		}
		return t.q.each(text, args, func(rows *sql.Rows) (bool, error) {
			var id, name string
			if err := rows.Scan(&id, &name); err != nil {
				return false, err
			}
			if _, changed := t.fresh[id]; changed {
				return true, nil
			}
			if len(name) > room {
				long = true
				return false, nil
			}
			folders = append(folders, subfolder{id, name})
			return true, nil
		})
	}
	if err := look(`SELECT c.id, c.name FROM changes c INDEXED BY changes_name WHERE c.drive = ? AND c.parent = ? AND`+isLive,
		t.drive, folder); err != nil || long {
		return long, err
	}
	if t.under != nil {
		if err := look(`SELECT c.id, c.name FROM changes c INDEXED BY changes_then
			WHERE c.drive = ? AND c.parent = ? AND c.seq <= ? AND c.until > ? AND c.deleted = 0
				AND NOT EXISTS (SELECT 1 FROM changes o INDEXED BY changes_id WHERE o.drive = ? AND o.id = c.id AND o.seq <= ?)`,
			t.under.drive, folder, t.under.seq, t.under.seq, t.drive, t.seq); err != nil || long {
			return long, err
		}
	}
	return descend(folders)
}
