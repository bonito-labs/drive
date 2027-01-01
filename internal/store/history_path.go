package store

import (
	"database/sql"
	"encoding/json"
	"maps"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
)

// maxPathRows is how many versions a question about one path may look at to
// find out which entries it is about. With more, reading the log from its end
// comes to a full page sooner.
const maxPathRows = 5000

// everAt finds every entry that was ever at a path or below it, and may name
// others. No index has paths, but a path is the names of an entry and of the
// folders above it, and each of those is a version of its own. For someone
// limited to a folder it adds the folders above that one, as a change to them
// can be told as one to theirs. Without a path it is about all of that folder.
// ok is false when there is too much to look at.
func (q *conn) everAt(spans []span, p, scope string) (ids []string, ok bool, err error) {
	return q.everIn(spans, p, scope, maxPathRows)
}

// everIn is everAt that looks at no more than so many versions.
func (q *conn) everIn(spans []span, p, scope string, most int) (ids []string, ok bool, err error) {
	rows := 0
	// look adds what a query finds for each of some entries to all, and returns what is new.
	look := func(text string, from []string, all map[string]bool, more ...any) (found []string, err error) {
		for _, id := range from {
			for _, span := range spans {
				if err := q.each(text, append([]any{span.drive, id}, more...), func(r *sql.Rows) (bool, error) {
					var id string
					err := r.Scan(&id)
					if !all[id] {
						all[id] = true
						found = append(found, id)
					}
					rows++
					return rows <= most, err
				}); err != nil {
					return nil, err
				}
				if rows > most {
					return nil, nil
				}
			}
		}
		return found, nil
	}
	const below = `SELECT id FROM changes INDEXED BY changes_then WHERE drive = ? AND parent`
	at := []string{api.RootID}
	for name := range strings.SplitSeq(p, "/") {
		if at, err = look(below+` = ? AND name = ?`, at, map[string]bool{}, name); err != nil {
			return nil, false, err
		}
	}
	if p == "" {
		at = []string{scope}
	}
	all := map[string]bool{}
	for _, id := range at {
		all[id] = true
	}
	for len(at) > 0 {
		if len(at) == 1 {
			at, err = look(below+` = ?`, at, all)
		} else {
			// Ask once per span, even when a wide folder has many leaves.
			at, err = look(below+inList, []string{idList(at)}, all)
		}
		if err != nil {
			return nil, false, err
		}
	}
	if scope != "" {
		// A folder above may also have been below the path, so all cannot tell
		// which ones the way up has been to.
		above := map[string]bool{scope: true}
		for up := []string{scope}; len(up) > 0; {
			if up, err = look(`SELECT parent FROM changes INDEXED BY changes_id WHERE drive = ? AND id = ?`, up, above); err != nil {
				return nil, false, err
			}
		}
		maps.Copy(all, above)
	}
	for id := range all {
		ids = append(ids, id)
	}
	return ids, rows <= most, nil
}

// oneOf limits a query to these entries.
func oneOf(ids []string) (string, any) {
	if len(ids) == 1 { // then the index has them in order
		return ` AND c.id = ?`, ids[0]
	}
	return ` AND c.id` + inList, idList(ids)
}

const inList = ` IN (SELECT value FROM json_each(?))`

func idList(ids []string) string {
	list, _ := json.Marshal(append([]string{}, ids...))
	return string(list)
}
