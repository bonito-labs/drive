package store

import (
	"cmp"
	"database/sql"
	"maps"
	"slices"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

// difference is one entry of a draft that is not as it is on the drive.
type difference struct {
	api.DraftChange
	is    node // in the draft
	was   node // on the drive, as the draft last saw it; without an id if it was not there
	since int64
}

// state finds an entry with its path, and whether it is there.
func (t *tree) state(id string) (node, bool, error) {
	n, ok, err := t.node(id)
	if err != nil || !ok {
		return node{}, false, err
	}
	var alive bool
	n.Path, alive, err = t.path(id)
	return n, alive, err
}

func (a node) sameContent(b node) bool { return a.CID == b.CID && a.Exec == b.Exec }
func (a node) samePlace(b node) bool   { return a.Parent == b.Parent && a.Name == b.Name }

// changed compares a draft with its drive as of the last update, by path.
func (q *conn) changed(in access) ([]difference, error) {
	draft := in.tree.drive
	f, err := q.fork(draft)
	if err != nil {
		return nil, err
	}
	var synced int64
	if _, err := q.get(`SELECT synced FROM drafts WHERE n = ?`, []any{draft}, &synced); err != nil {
		return nil, err
	}
	was := q.tree(f.parent, synced)
	scopeWas := "" // where the drive has what the caller sees
	if in.folder != "" {
		if scopeWas, _, err = was.path(in.folder); err != nil {
			return nil, err
		}
	}
	open, err := q.conflicts(in.tree)
	if err != nil {
		return nil, err
	}
	copies, said := map[string]string{}, map[string]bool{}
	for id, c := range open {
		copies[c.copy.ID] = id
		is, _, err := in.tree.node(id)
		if err != nil {
			return nil, err
		}
		old, _, err := was.node(id)
		if err != nil {
			return nil, err
		}
		if is.CID == old.CID { // the draft took what the drive has
			delete(open, id)
			touched, err := q.touched(draft, c.copy.ID, forever)
			if err != nil {
				return nil, err
			}
			if said[id] = c.copy.CID == old.CID && !touched; !said[id] {
				delete(copies, c.copy.ID)
			}
		}
	}
	type touched struct {
		id    string
		since int64
	}
	var ids []touched
	if err := q.each(`SELECT id, since FROM drafted WHERE drive = ?`, []any{draft}, func(rows *sql.Rows) (bool, error) {
		var d touched
		err := rows.Scan(&d.id, &d.since)
		ids = append(ids, d)
		return true, err
	}); err != nil {
		return nil, err
	}
	slices.SortStableFunc(ids, func(a, b touched) int { // conflict copies last
		return cmp.Compare(len(copies[a.id]), len(copies[b.id]))
	})
	var all []difference
	for _, t := range ids {
		if said[copies[t.id]] {
			continue // it shows with the file it is a copy of
		}
		d, ok, err := in.tree.compare(was, t.id)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		d.since = t.since
		if c, ok := open[t.id]; ok && in.sees(c.copy.Path) {
			d.Conflict, d.Reason = &c.copy.Entry, c.reason
		}
		if in.folder != "" && !d.within(in.path, scopeWas) {
			continue
		}
		all, said[t.id] = append(all, d), true
	}
	slices.SortFunc(all, func(a, b difference) int {
		if a.Entry.Path != b.Entry.Path {
			return strings.Compare(a.Entry.Path, b.Entry.Path)
		}
		if a.Entry.Deleted != b.Entry.Deleted { // one makes room for the other
			if a.Entry.Deleted {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Entry.ID, b.Entry.ID)
	})
	return all, nil
}

// countDeleted says how many files go with each deleted folder. What the draft
// has elsewhere, or lists as a change of its own, is not one of them.
func (q *conn) countDeleted(in access, base int64, all []difference) error {
	f, err := q.fork(in.tree.drive)
	if err != nil {
		return err
	}
	was, listed := q.tree(f.parent, base), map[string]bool{}
	for _, d := range all {
		listed[d.Entry.ID] = true
	}
	var count func(folder string) (int, error)
	count = func(folder string) (files int, err error) {
		below, err := was.all(folder)
		if err != nil {
			return 0, err
		}
		for _, n := range below {
			switch {
			case listed[n.ID]:
			case n.Kind == api.File:
				files++
			default:
				more, err := count(n.ID)
				if err != nil {
					return 0, err
				}
				files += more
			}
		}
		return files, nil
	}
	for i, d := range all {
		if d.Kind == api.OpDelete && d.Entry.Kind == api.Folder {
			if all[i].Files, err = count(d.Entry.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

func (sc *scope) veilChange(d *api.DraftChange) error {
	for _, e := range []*api.Entry{&d.Entry, d.Was, d.Conflict} {
		if e != nil {
			if err := sc.veil(e); err != nil {
				return err
			}
		}
	}
	return nil
}

// within makes a change one of a folder, and reports whether it is. What came
// from elsewhere is new there, and what went elsewhere is gone.
func (d *difference) within(is, was string) bool {
	here := d.Kind != api.OpDelete && names.Within(d.Entry.Path, is)
	before := d.Was != nil && was != "" && names.Within(d.Was.Path, was)
	switch {
	case here && !before && d.Was != nil:
		if d.Was, d.Kind = nil, api.OpPut; d.Entry.Kind == api.Folder {
			d.Kind = api.OpMkdir
		}
	case before && !here && d.Kind != api.OpDelete:
		d.Kind, d.Entry, d.Conflict, d.Reason = api.OpDelete, *d.Was, nil, ""
		d.Entry.Deleted = true
	}
	return here || before
}

// compare says how an entry differs from what it was, if it does.
func (t *tree) compare(was *tree, id string) (d difference, ok bool, err error) {
	is, there, err := t.state(id)
	if err != nil {
		return d, false, err
	}
	old, before, err := was.state(id)
	if err != nil || !there && !before {
		return d, false, err
	}
	d.is, d.Entry = is, is.Entry
	if before {
		d.was, d.Was = old, &old.Entry
	}
	switch {
	case !there:
		if _, alive, err := t.path(old.Parent); err != nil || !alive { // it goes with its folder
			return d, false, err
		}
		d.Kind, d.Entry, d.is.Deleted = api.OpDelete, old.Entry, true
		d.Entry.Deleted = true
	case !before && old.ID != "":
		d.Kind = api.OpRestore
	case !before && is.Kind == api.Folder:
		d.Kind = api.OpMkdir
	case !before || is.Kind == api.File && !is.sameContent(old):
		d.Kind = api.OpPut
	case !is.samePlace(old):
		d.Kind = api.OpMove
	default:
		return d, false, nil
	}
	return d, true, nil
}

// conflict is what the drive says about an entry that could not be merged.
type conflict struct {
	copy   node
	base   int64
	reason string
}

// conflicts finds the open ones: those whose copy is there in that tree.
func (q *conn) conflicts(t *tree) (map[string]conflict, error) {
	type row struct {
		id, copy, reason string
		base             int64
	}
	var rows []row
	if err := q.each(`SELECT id, copy, base, reason FROM conflicts WHERE drive = ?`, []any{t.drive}, func(r *sql.Rows) (bool, error) {
		var c row
		err := r.Scan(&c.id, &c.copy, &c.base, &c.reason)
		rows = append(rows, c)
		return true, err
	}); err != nil {
		return nil, err
	}
	open := map[string]conflict{}
	for _, r := range rows {
		n, ok, err := t.node(r.copy)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		var alive bool
		if n.Path, alive, err = t.path(r.copy); err != nil {
			return nil, err
		}
		if !alive {
			continue
		}
		if _, there, err := t.path(r.id); err != nil {
			return nil, err
		} else if !there { // whoever deleted the file may have put the copy in its place
			if touched, err := q.touched(t.drive, r.copy, t.seq); err != nil {
				return nil, err
			} else if touched {
				continue
			}
		}
		open[r.id] = conflict{n, r.base, r.reason}
	}
	return open, nil
}

// arrange brings entries into the state they should have, in an order in which
// every step is a valid change. It returns those that cannot be placed, because
// something else has their place or their folder is not there. Then others may
// have a name for the moment, so the commit has to start over without them.
func (c *commit) arrange(all []node) ([]node, error) {
	waiting := slices.Clone(all)
	aside := map[string]string{} // where those were that have another name for the moment
	for len(waiting) > 0 {
		inside, err := c.above(waiting)
		if err != nil {
			return nil, err
		}
		later := waiting[:0:0]
		for _, n := range waiting {
			if done, err := c.place(n, inside, aside); err != nil {
				return nil, err
			} else if !done {
				later = append(later, n)
			}
		}
		if len(later) == len(waiting) {
			if moved, err := c.setAside(waiting, aside); err != nil {
				return nil, err
			} else if !moved {
				return waiting, nil
			}
		}
		waiting = later
	}
	return nil, nil
}

// above counts for every folder what still has to leave it.
func (c *commit) above(waiting []node) (map[string]bool, error) {
	above := map[string]bool{}
	for _, n := range waiting {
		now, ok, err := c.tree.node(n.ID)
		if err != nil {
			return nil, err
		}
		if !ok || now.Deleted || n.Deleted {
			continue
		}
		for id := now.Parent; id != api.RootID && !above[id]; {
			above[id] = true
			if now, _, err = c.tree.node(id); err != nil {
				return nil, err
			}
			id = now.Parent
		}
	}
	return above, nil
}

// place makes one entry what it should be, if nothing is in the way yet.
func (c *commit) place(n node, inside map[string]bool, aside map[string]string) (bool, error) {
	now, known, err := c.tree.node(n.ID)
	if err != nil {
		return false, err
	}
	path, died, err := c.tree.last(n.ID)
	if err != nil {
		return false, err
	}
	if n.Deleted {
		if !known || now.Deleted {
			return true, nil
		}
		if n.Kind == api.Folder && inside[n.ID] {
			return false, nil
		}
		if was, moved := aside[n.ID]; moved {
			path = was
			old, _, err := c.tree.stored(n.ID)
			if err != nil {
				return false, err
			}
			now.Parent, now.Name = old.Parent, old.Name
		}
		now.Deleted = true
		_, err := c.save(api.OpDelete, now, path)
		return err == nil, err
	}
	moves := !known || died != 0 || !now.samePlace(n)
	if moves {
		if _, alive, err := c.tree.path(n.Parent); err != nil || !alive {
			return false, err
		}
		if other, taken, err := c.tree.child(n.Parent, n.Name); err != nil || taken && other.ID != n.ID {
			return false, err
		}
		if known && died == 0 && n.Kind == api.Folder {
			if within, err := c.tree.below(n.Parent, n.ID); err != nil || within {
				return false, err
			}
		}
	}
	edited := n.Kind == api.File && (!known || !now.sameContent(n))
	enters := false // the scope, where nobody may see what it was before
	if moves && edited && known && died == 0 && c.scope.folder != "" {
		if enters, err = c.tree.below(n.Parent, c.scope.folder); err != nil {
			return false, err
		}
	}
	switch {
	case !known && n.Kind == api.Folder:
		_, err = c.save(api.OpMkdir, n, "")
	case !known:
		_, err = c.save(api.OpPut, n, "")
	case died != 0:
		_, err = c.save(api.OpRestore, n, "")
	default:
		if enters {
			now.Size, now.CID, now.Exec, now.ModTime = n.Size, n.CID, n.Exec, n.ModTime
			if _, err = c.save(api.OpPut, now, path); err != nil {
				return false, err
			}
		}
		if moves {
			now.Parent, now.Name = n.Parent, n.Name
			if _, err = c.save(api.OpMove, now, path); err != nil {
				return false, err
			}
			if path, _, err = c.tree.path(n.ID); err != nil {
				return false, err
			}
		}
		if edited && !enters {
			_, err = c.save(api.OpPut, n, path)
		}
	}
	if _, listed := c.lists[n.CID]; err == nil && edited && !listed {
		c.lists[n.CID], err = c.t.blocksOf(n.CID)
	}
	return err == nil, err
}

// below reports whether a folder is another one or somewhere in it.
func (t *tree) below(id, folder string) (bool, error) {
	for id != api.RootID {
		if id == folder {
			return true, nil
		}
		n, ok, err := t.node(id)
		if err != nil || !ok {
			return false, err
		}
		id = n.Parent
	}
	return false, nil
}

// setAside gives one waiting entry another name for the moment, when entries
// wait for each other's places.
func (c *commit) setAside(waiting []node, aside map[string]string) (bool, error) {
	waits := map[string]bool{}
	for _, n := range waiting {
		_, moved := aside[n.ID]
		waits[n.ID] = !moved
	}
	for _, n := range waiting {
		if n.Deleted {
			continue
		}
		self, _, err := c.tree.node(n.ID)
		if err != nil {
			return false, err
		}
		out := map[string]bool{} // what is in the way, and whether it has to leave n
		if other, taken, err := c.tree.child(n.Parent, n.Name); err != nil {
			return false, err
		} else if taken && other.ID != n.ID {
			out[other.ID] = false
		}
		if within, err := c.tree.below(n.Parent, n.ID); err != nil {
			return false, err
		} else if within {
			for id := n.Parent; id != n.ID; {
				out[id] = true
				up, _, err := c.tree.node(id)
				if err != nil {
					return false, err
				}
				id = up.Parent
			}
		}
		for _, id := range slices.Sorted(maps.Keys(out)) {
			if !waits[id] {
				continue
			}
			now, _, err := c.tree.node(id)
			if err != nil {
				return false, err
			}
			path, _, err := c.tree.path(id)
			if err != nil {
				return false, err
			}
			aside[id] = path
			if out[id] {
				now.Parent = self.Parent
			}
			now.Name = "moving " + id
			_, err = c.save(api.OpMove, now, path)
			return err == nil, err
		}
	}
	return false, nil
}
