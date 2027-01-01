package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

// Touch says who changed something last, and when.
type Touch struct {
	Seq   int64     `json:"seq"`
	Time  time.Time `json:"time"`
	Actor api.Actor `json:"actor"`
}

// maxLatest is how many folders one question can name.
const maxLatest = 200

// touch notes the commit on every folder above what it changed, before and after.
func (c *commit) touch() error {
	if c.updating {
		return nil
	}
	now, then := map[string]bool{}, map[string]bool{}
	up := func(id string, seen map[string]bool, get func(string) (node, bool, error)) error {
		for id != api.RootID && id != "" && !seen[id] {
			seen[id] = true
			n, ok, err := get(id)
			if err != nil || !ok {
				return err
			}
			id = n.Parent
		}
		return nil
	}
	for _, r := range c.log {
		if err := up(r.n.Parent, now, c.tree.node); err != nil {
			return err
		}
		if r.op != api.OpMove {
			continue
		}
		old, ok, err := c.tree.stored(r.n.ID)
		if err != nil {
			return err
		}
		if ok {
			if err := up(old.Parent, then, c.tree.stored); err != nil {
				return err
			}
		}
	}
	for id := range then {
		now[id] = true
	}
	for id := range now {
		if err := c.t.exec(`INSERT INTO latest (drive, folder, seq) VALUES (?, ?, ?) ON CONFLICT DO UPDATE SET seq = excluded.seq`, c.drive, id, c.seq); err != nil {
			return err
		}
	}
	return nil
}

const latestTouch = `l.seq, k.time, k.user, k.name, k.label, k.kind, k.session
	FROM latest l JOIN commits k ON k.drive = l.drive AND k.seq = l.seq WHERE l.drive = ?`

// Latest says of each of these folders when something in it changed last. One
// that the caller cannot see, or in which nothing changed, is left out.
func (d *Drive) Latest(ctx context.Context, folders []string) (map[string]Touch, error) {
	if len(folders) > maxLatest {
		return nil, api.Errorf(api.CodeInvalid, "Ask for at most %d folders at a time.", maxLatest)
	}
	found := map[string]Touch{}
	err := d.view(ctx, func(a access) error {
		q := a.tree.q
		var parent, synced int64
		if d.n < 0 {
			if _, err := q.get(`SELECT parent, synced FROM drafts WHERE n = ?`, []any{d.n}, &parent, &synced); err != nil {
				return err
			}
		}
		// A draft may need its parent, and folder access depends on where
		// each folder was at the time of its last change.
		var batch []string
		if d.n >= 0 && a.folder == "" && len(folders) > 1 {
			batch = make([]string, 0, len(folders))
		}
		for _, id := range folders {
			p, alive, err := a.tree.path(id)
			if err != nil {
				return err
			}
			if !alive || !names.Within(p, a.path) {
				continue
			}
			if batch != nil {
				batch = append(batch, id)
				continue
			}
			var t Touch
			var at int64
			read := func(drive, upTo int64) (bool, error) {
				return q.get(`SELECT `+latestTouch+` AND l.folder = ? AND l.seq <= ?`, []any{drive, id, upTo},
					&t.Seq, &at, &t.Actor.User, &t.Actor.Name, &t.Actor.Label, &t.Actor.Kind, &t.Actor.Session)
			}
			from := d.n
			ok, err := read(from, forever)
			if err == nil && !ok && d.n < 0 {
				from = parent
				ok, err = read(from, synced)
			}
			if ok && a.folder != "" { // it may have come here from where the caller sees nothing
				var then string
				if then, _, err = q.tree(from, t.Seq).path(id); err == nil {
					ok, err = a.saw(then, t.Seq)
				}
			}
			if err != nil {
				return err
			}
			if ok {
				t.Time = time.Unix(0, at).UTC()
				found[id] = t
			}
		}
		if len(batch) == 0 {
			return nil
		}
		ids, _ := json.Marshal(batch)
		return q.each(`SELECT l.folder, `+latestTouch+` AND l.folder IN (SELECT value FROM json_each(?))`, []any{d.n, string(ids)}, func(r *sql.Rows) (bool, error) {
			var id string
			var t Touch
			var at int64
			if err := r.Scan(&id, &t.Seq, &at, &t.Actor.User, &t.Actor.Name, &t.Actor.Label, &t.Actor.Kind, &t.Actor.Session); err != nil {
				return false, err
			}
			t.Time = time.Unix(0, at).UTC()
			found[id] = t
			return true, nil
		})
	})
	return found, err
}
