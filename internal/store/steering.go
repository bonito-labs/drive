package store

import (
	"context"
	"database/sql"
	"slices"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/rules"
)

var _ api.Steering = (*Drive)(nil)
var _ api.SteeringStarter = (*Drive)(nil)

// How many changes, and entries of moved folders, one look goes through.
const steeringScan = 50_000

func (a access) looks() error {
	if !a.decides() {
		return api.Errorf(api.CodeForbidden, "Only a person who sees the whole drive can ask this, on a computer they signed in on.")
	}
	return nil
}

func (d *Drive) SteeringNews(ctx context.Context) (api.SteeringNews, error) {
	news := api.SteeringNews{Changes: []api.SteeringChange{}}
	first := false
	err := d.view(ctx, func(a access) error {
		if err := a.looks(); err != nil {
			return err
		}
		var looked int64
		known, err := a.tree.q.get(`SELECT looked FROM members WHERE drive = ? AND user = ? AND looked IS NOT NULL`, []any{d.n, a.actor.User}, &looked)
		if news.Seq = a.seq; err != nil || d.n < 0 {
			return err // a draft is looked at before it is accepted
		}
		if first = !known; first {
			return nil
		}
		return a.steeredSince(looked, &news)
	})
	if err == nil && first {
		err = d.StartSteering(ctx, news.Seq)
	}
	return news, err
}

func (d *Drive) SawSteering(ctx context.Context, seq int64) error {
	return d.rememberSteering(ctx, seq, false)
}

func (d *Drive) StartSteering(ctx context.Context, seq int64) error {
	return d.rememberSteering(ctx, seq, true)
}

func (d *Drive) rememberSteering(ctx context.Context, seq int64, firstOnly bool) error {
	return d.s.write(ctx, func(t *txn) error {
		a, err := d.access(t.conn)
		if err != nil {
			return err
		}
		if err := a.looks(); err != nil {
			return err
		}
		if err := api.Ahead(seq, a.seq); err != nil {
			return err
		}
		if firstOnly {
			return t.exec(`UPDATE members SET looked = ? WHERE drive = ? AND user = ? AND looked IS NULL`, seq, d.n, a.actor.User)
		}
		return t.exec(`UPDATE members SET looked = MAX(COALESCE(looked, 0), ?) WHERE drive = ? AND user = ?`, seq, d.n, a.actor.User)
	})
}

// steeredSince finds what others changed after a seq of what agents and
// programs follow, and that is still there.
func (a access) steeredSince(seq int64, news *api.SteeringNews) error {
	type change struct {
		node
		op   api.OpKind
		was  string
		time int64
	}
	var all []change
	scanned := 0
	if err := a.tree.q.each(`SELECT `+nodeColumns+`, c.op, c.was, k.time FROM changes c`+nodeJoin+
		`WHERE c.drive = ? AND c.seq > ? AND c.deleted = 0 AND k.user <> ? ORDER BY c.seq DESC, c.n DESC LIMIT ?`,
		[]any{a.tree.drive, seq, a.actor.User, steeringScan}, func(rows *sql.Rows) (bool, error) {
			var c change
			var err error
			scanned++
			c.node, err = scanNode(rows, &c.op, &c.was, &c.time)
			if err == nil && (steersAt(c.node, c.Path) || c.Kind == api.Folder && (c.op == api.OpMove || c.op == api.OpRestore)) {
				all = append(all, c)
			}
			return true, err
		}); err != nil {
		return err
	}
	news.More = scanned == steeringScan
	had := map[string]bool{}
	add := func(n node, by change) bool {
		if had[n.ID] {
			return true
		}
		if len(news.Changes) == api.MaxSteeringNews {
			news.More = true
			return false
		}
		had[n.ID] = true
		n.Actor = by.Actor
		news.Changes = append(news.Changes, api.SteeringChange{Entry: n.Entry, Time: time.Unix(0, by.time).UTC()})
		return true
	}
	left := steeringScan
	for _, c := range all {
		now, there, err := a.tree.node(c.ID)
		if err != nil {
			return err
		}
		if there {
			now.Path, there, err = a.tree.path(c.ID)
		}
		if err != nil {
			return err
		}
		if !there {
			continue
		}
		if steersAt(now, now.Path) {
			if !add(now, c) {
				return nil
			}
			continue
		}
		if c.Kind != api.Folder {
			continue
		}
		// What came to where it is followed, or came back.
		if _, err := a.tree.walk(now, "", true, func(n node) (bool, error) {
			if left--; left < 0 {
				news.More = true
				return false, nil
			}
			if n.Kind != api.File || !rules.Steers(n.Path) || c.op == api.OpMove && rules.Steers(c.was+n.Path[len(now.Path):]) {
				return true, nil
			}
			return add(n, c), nil
		}); err != nil {
			return err
		}
	}
	slices.SortStableFunc(news.Changes, func(a, b api.SteeringChange) int { return b.Time.Compare(a.Time) })
	return nil
}

// steersAt reports whether agents and programs follow a file, or what is in a folder.
func steersAt(n node, path string) bool {
	if n.Kind == api.Folder {
		path += "/x"
	}
	return rules.Steers(path)
}
