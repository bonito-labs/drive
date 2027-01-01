package store

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

const forever = 9223372036854775807

var bg = context.Background()

// node is one version of an entry. Its Path is where it was when it changed,
// until something puts the derived path there.
type node struct {
	api.Entry
	until int64
}

const (
	nodeColumns = `c.id, c.parent, c.name, c.kind, c.seq, c.size, c.cid, c.exec, c.mtime, c.deleted, c.copy_of, c.path, c.until, k.user, k.name, k.label, k.kind, k.session`
	nodeJoin    = ` JOIN commits k ON k.drive = c.drive AND k.seq = c.seq `
	isNow       = ` c.until = 9223372036854775807 `
	isLive      = isNow + ` AND c.deleted = 0 `
)

type scanner interface{ Scan(dest ...any) error }

func scanNode(row scanner, more ...any) (node, error) {
	var n node
	var cid []byte
	var mtime int64
	err := row.Scan(append([]any{&n.ID, &n.Parent, &n.Name, &n.Kind, &n.Rev, &n.Size, &cid, &n.Exec, &mtime, &n.Deleted, &n.CopyOf, &n.Path, &n.until,
		&n.Actor.User, &n.Actor.Name, &n.Actor.Label, &n.Actor.Kind, &n.Actor.Session}, more...)...)
	n.CID, n.ModTime = hex.EncodeToString(cid), time.Unix(0, mtime).UTC()
	return n, err
}

func (q *conn) node(text string, args ...any) (node, bool, error) {
	var n node
	found := false
	err := q.each(text, args, func(rows *sql.Rows) (bool, error) {
		var err error
		n, err = scanNode(rows)
		found = err == nil
		return false, err
	})
	return n, found, err
}

type slotKey struct{ parent, fold string }

// tree is a drive after one seq, or now when seq is forever. Changes that a
// commit has made so far are in fresh.
type tree struct {
	q     *conn
	drive int64
	seq   int64
	under *tree // for a draft, the drive as it was when the draft was made
	err   error
	known map[string]node
	at    map[string]node // folders by "parent/fold"
	fresh map[string]node
	names map[string]string // "parent/fold" to the id of a fresh entry
	meter *meter            // of the story that walks it, if one does
	miss  *slotKey          // last vacant slot, checked twice when creating a file by path
}

func (t *tree) metered(m *meter) *tree {
	for u := t; u != nil; u = u.under {
		u.meter = m
	}
	return t
}

func (q *conn) tree(drive, seq int64) *tree {
	t := &tree{q: q, drive: drive, seq: seq, known: map[string]node{}, at: map[string]node{}}
	if drive < 0 {
		f, err := q.fork(drive)
		if t.err = err; seq <= f.seq {
			t.drive = f.parent
		} else {
			t.under = q.tree(f.parent, f.seq)
		}
	}
	return t
}

// touched reports whether a draft has a version of its own of an entry.
func (t *tree) touched(id string) (bool, error) {
	var one int
	return t.q.get(`SELECT 1 FROM changes c INDEXED BY changes_id WHERE c.drive = ? AND c.id = ? AND c.seq <= ? LIMIT 1`, []any{t.drive, id, t.seq}, &one)
}

// stored is the entry without what the running commit did to it.
func (t *tree) stored(id string) (node, bool, error) {
	if n, ok := t.known[id]; ok {
		return n, true, nil
	}
	if t.err != nil {
		return node{}, false, t.err
	}
	if err := t.meter.spend(readSteps); err != nil {
		return node{}, false, err
	}
	var n node
	var ok bool
	var err error
	if t.seq == forever {
		n, ok, err = t.q.node(`SELECT `+nodeColumns+` FROM changes c INDEXED BY changes_now`+nodeJoin+
			`WHERE c.drive = ? AND c.id = ? AND`+isNow, t.drive, id)
	} else {
		n, ok, err = t.q.node(`SELECT `+nodeColumns+` FROM changes c INDEXED BY changes_id`+nodeJoin+
			`WHERE c.drive = ? AND c.id = ? AND c.seq <= ? AND c.until > ? ORDER BY c.seq DESC LIMIT 1`, t.drive, id, t.seq, t.seq)
	}
	if err == nil && !ok && t.under != nil {
		if n, ok, err = t.under.stored(id); ok {
			n.until = forever
		}
	}
	if ok {
		t.known[id] = n
	}
	return n, ok, err
}

func (t *tree) node(id string) (node, bool, error) {
	if err := t.meter.spend(1); err != nil {
		return node{}, false, err
	}
	if n, ok := t.fresh[id]; ok {
		return n, true, nil
	}
	return t.stored(id)
}

// top finds what was deleted, an entry or a folder above it, and says whether
// the running commit did that. Without one the node has no id.
func (t *tree) top(id string) (n node, running bool, err error) {
	for id != api.RootID {
		if n, running = t.fresh[id]; !running {
			if n, _, err = t.stored(id); err != nil {
				return n, false, err
			}
		}
		if n.Deleted {
			return n, running, nil
		}
		id = n.Parent
	}
	return node{}, false, nil
}

// path returns where an entry is, or for one that is gone where it last was,
// and whether it and every folder above it exist.
func (t *tree) path(id string) (string, bool, error) {
	p, died, err := t.last(id)
	return p, died == 0, err
}

// last is path with the seq in which the entry went away, or 0.
func (t *tree) last(id string) (p string, died int64, err error) {
	var parts []string
	for id != api.RootID {
		n, ok, err := t.node(id)
		if err != nil || !ok {
			return "", -1, err
		}
		if n.Deleted {
			parts, died = append(parts, n.Path), n.Rev
			break
		}
		parts = append(parts, n.Name)
		id = n.Parent
	}
	slices.Reverse(parts)
	return strings.Join(parts, "/"), died, nil
}

// child finds the entry that keeps name from being used in a folder, even when
// it is spelled in another case.
func (t *tree) child(parent, name string) (node, bool, error) {
	fold := names.Fold(name)
	if id, ok := t.names[parent+"/"+fold]; ok {
		return t.fresh[id], true, nil
	}
	n, ok := t.at[parent+"/"+fold]
	if !ok {
		if t.miss != nil && t.miss.parent == parent && t.miss.fold == fold {
			return node{}, false, nil
		}
		var err error
		if n, ok, err = t.slot(parent, fold); err != nil {
			return n, false, err
		}
		if !ok {
			t.miss = &slotKey{parent, fold}
			return node{}, false, nil
		}
		if n.Kind == api.Folder {
			t.at[parent+"/"+fold] = n
		}
	}
	if _, moved := t.fresh[n.ID]; moved {
		return node{}, false, nil
	}
	return n, true, nil
}

// slot is child without what the running commit did.
func (t *tree) slot(parent, fold string) (node, bool, error) {
	if t.err != nil {
		return node{}, false, t.err
	}
	n, ok, err := t.q.node(`SELECT `+nodeColumns+` FROM changes c INDEXED BY changes_fold`+nodeJoin+
		`WHERE c.drive = ? AND c.parent = ? AND c.fold = ? AND c.seq <= ? AND`+isLive, t.drive, parent, fold, t.seq)
	if err == nil && !ok && t.seq != forever {
		n, ok, err = t.q.node(`SELECT `+nodeColumns+` FROM changes c INDEXED BY changes_fold_then`+nodeJoin+
			`WHERE c.drive = ? AND c.parent = ? AND c.fold = ? AND c.seq <= ? AND c.until > ? AND c.until < 9223372036854775807 AND c.deleted = 0`, t.drive, parent, fold, t.seq, t.seq)
	}
	if err == nil && !ok && t.under != nil {
		n, ok, err = t.under.slot(parent, fold)
		return t.over(n, ok, err)
	}
	return n, ok, err
}

// over drops an entry of the drive below that this draft has its own version of.
func (t *tree) over(n node, ok bool, err error) (node, bool, error) {
	if err != nil || !ok {
		return n, false, err
	}
	n.until = forever
	hidden, err := t.touched(n.ID)
	return n, !hidden, err
}

// named finds the entry with exactly this name.
func (t *tree) named(parent, name string) (node, bool, error) {
	if t.seq == forever {
		n, ok, err := t.child(parent, name)
		return n, ok && n.Name == name, err
	}
	if t.err != nil {
		return node{}, false, t.err
	}
	n, ok, err := t.q.node(`SELECT `+nodeColumns+` FROM changes c INDEXED BY changes_then`+nodeJoin+
		`WHERE c.drive = ? AND c.parent = ? AND c.name = ? AND c.seq <= ? AND c.until > ? AND c.deleted = 0`,
		t.drive, parent, name, t.seq, t.seq)
	if err == nil && !ok && t.under != nil {
		n, ok, err = t.under.named(parent, name)
		return t.over(n, ok, err)
	}
	return n, ok, err
}

// find returns the entry at exactly this path.
func (t *tree) find(p string) (node, bool, error) {
	parent := api.RootID
	var n node
	for part := range strings.SplitSeq(p, "/") {
		var ok bool
		var err error
		if n, ok, err = t.named(parent, part); err != nil || !ok {
			return node{}, false, err
		}
		parent = n.ID
	}
	n.Path = p
	return n, true, nil
}

// put makes n part of the running commit.
func (t *tree) put(n node) {
	t.miss = nil
	if t.fresh == nil {
		t.fresh, t.names = map[string]node{}, map[string]string{}
	}
	if old, ok := t.fresh[n.ID]; ok && !old.Deleted {
		key := old.Parent + "/" + names.Fold(old.Name)
		if t.names[key] == n.ID {
			delete(t.names, key)
		}
	}
	t.fresh[n.ID] = n
	if !n.Deleted {
		t.names[n.Parent+"/"+names.Fold(n.Name)] = n.ID
	}
}

// childQuery reads one layer of the tree in name order.
func (t *tree) childQuery(parent, after string, limit int) (string, []any) {
	text, args := `SELECT `+nodeColumns+` FROM changes c INDEXED BY changes_name`+nodeJoin+
		`WHERE c.drive = ? AND c.parent = ? AND c.name > ? AND`+isLive+`ORDER BY c.name LIMIT ?`, []any{t.drive, parent, after, limit}
	if t.seq != forever {
		text, args = `SELECT `+nodeColumns+` FROM changes c INDEXED BY changes_then`+nodeJoin+
			`WHERE c.drive = ? AND c.parent = ? AND c.name > ? AND c.seq <= ? AND c.until > ? AND c.deleted = 0 ORDER BY c.name LIMIT ?`,
			[]any{t.drive, parent, after, t.seq, t.seq, limit}
	}
	return text, args
}

// children reads up to limit entries of a folder in name order, after a name.
func (t *tree) children(parent, after string, limit int) ([]node, error) {
	if t.err != nil {
		return nil, t.err
	}
	text, args := t.childQuery(parent, after, limit)
	all, err := t.q.nodes(text, args...)
	if err != nil || t.under == nil {
		return all, err
	}
	below, err := t.q.nodes(`SELECT `+nodeColumns+` FROM changes c INDEXED BY changes_then`+nodeJoin+
		`WHERE c.drive = ? AND c.parent = ? AND c.name > ? AND c.seq <= ? AND c.until > ? AND c.deleted = 0
			AND NOT EXISTS (SELECT 1 FROM changes o INDEXED BY changes_id WHERE o.drive = ? AND o.id = c.id AND o.seq <= ?) ORDER BY c.name LIMIT ?`,
		t.under.drive, parent, after, t.under.seq, t.under.seq, t.drive, t.seq, limit)
	for i := range below {
		below[i].until = forever
	}
	all = append(all, below...)
	slices.SortFunc(all, func(a, b node) int { return strings.Compare(a.Name, b.Name) })
	return all[:min(limit, len(all))], err
}

func (q *conn) nodes(text string, args ...any) ([]node, error) {
	var all []node
	err := q.each(text, args, func(rows *sql.Rows) (bool, error) {
		n, err := scanNode(rows)
		all = append(all, n)
		return true, err
	})
	return all, err
}

// For a batch with no match the walker needs names for the cursor and
// folder IDs for recursion. On the first match use the usual full query.
func (t *tree) walkBatch(parent, after string, limit int, contains string) ([]node, error) {
	if contains == "" {
		return t.children(parent, after, limit)
	}
	var batch []node
	var folder sql.NullString
	var name string
	var hit bool
	err := t.q.each(`SELECT c.name, CASE WHEN c.kind = 'folder' THEN c.id END FROM changes c INDEXED BY changes_name
		WHERE c.drive = ? AND c.parent = ? AND c.name > ? AND`+isLive+`ORDER BY c.name LIMIT ?`,
		[]any{t.drive, parent, after, limit}, func(rows *sql.Rows) (bool, error) {
			if err := rows.Scan(&name, &folder); err != nil {
				return false, err
			}
			if strings.Contains(name, contains) {
				hit = true
				return false, nil
			}
			var n node
			n.Name = name
			if folder.Valid {
				n.ID, n.Kind = folder.String, api.Folder
			}
			batch = append(batch, n)
			return true, nil
		})
	if err != nil || !hit {
		return batch, err
	}
	return t.children(parent, after, limit)
}

// walk visits everything below a folder in path order, starting after a path
// relative to it. Path order puts "a.txt" between "a" and "a/b", so what is in
// a folder waits until the names that sort before its slash are done.
func (t *tree) walk(folder node, after string, recursive bool, visit func(n node) (bool, error)) (bool, error) {
	return t.walkMatching(folder, after, recursive, "", visit)
}

func (t *tree) walkMatching(folder node, after string, recursive bool, contains string, visit func(node) (bool, error)) (bool, error) {
	inside := func(n node, after string) (bool, error) { return t.walkMatching(n, after, true, contains, visit) }
	at := func(name string) string { return strings.TrimPrefix(folder.Path+"/"+name, "/") }
	var waiting []node
	last, rest, deeper := strings.Cut(after, "/")
	if last != "" && recursive {
		for i := 1; i <= len(last); i++ {
			if i < len(last) && last[i] >= '/' || i == len(last) && deeper {
				continue
			}
			n, ok, err := t.named(folder.ID, last[:i])
			if err != nil {
				return false, err
			}
			if ok && n.Kind == api.Folder {
				n.Path = at(n.Name)
				waiting = append(waiting, n)
			}
		}
		if deeper {
			n, ok, err := t.named(folder.ID, last)
			if err != nil {
				return false, err
			}
			if ok && n.Kind == api.Folder {
				n.Path = at(n.Name)
				if more, err := inside(n, rest); err != nil || !more {
					return false, err
				}
			}
		}
	}
	if deeper {
		last += "/"
	}
	// A flat listing can stop scanning as soon as the page is full. Drafts
	// merge two ordered sets and recursion needs to suspend the scan.
	if !recursive && t.under == nil {
		if t.err != nil {
			return false, t.err
		}
		text, args := t.childQuery(folder.ID, last, -1)
		more := true
		err := t.q.each(text, args, func(rows *sql.Rows) (bool, error) {
			n, err := scanNode(rows)
			if err != nil {
				return false, err
			}
			n.Path = at(n.Name)
			more, err = visit(n)
			return more, err
		})
		return more, err
	}
	limit := 64
	for {
		batch, err := t.walkBatch(folder.ID, last, limit, contains)
		if err != nil {
			return false, err
		}
		for _, n := range batch {
			for len(waiting) > 0 && waiting[len(waiting)-1].Name+"/" < n.Name {
				next := waiting[len(waiting)-1]
				waiting = waiting[:len(waiting)-1]
				if more, err := inside(next, ""); err != nil || !more {
					return false, err
				}
			}
			n.Path = at(n.Name)
			if more, err := visit(n); err != nil || !more {
				return false, err
			}
			if recursive && n.Kind == api.Folder {
				waiting = append(waiting, n)
			}
			last = n.Name
		}
		if len(batch) < limit {
			break
		}
		limit = min(limit*4, 1024)
	}
	for _, next := range slices.Backward(waiting) {
		if more, err := inside(next, ""); err != nil || !more {
			return false, err
		}
	}
	return true, nil
}

// scope is the folder an access is limited to. It follows the folder when that
// is renamed or moved.
type scope struct {
	t      *tree
	folder string // entry id, empty for the whole drive
	path   string // where the folder is now
	since  int64  // the path has been this since that seq
	then   map[int64]string
	outer  []*scope // the folder has to be inside each of these
	main   *tree    // the drive, for someone who sees only this folder in a draft of it
	start  int64    // of a draft, for someone with access to only that: content that was gone by then is not for them

	stories map[int64]*story // by seq, nil for a commit that needs none
	told    int              // how many changes they have
	ctx     context.Context  // of the question, when it only reads
	budget  int              // steps for one story
	meter   *meter           // of the story that is being worked out
}

// newScope fails with not_found when the folder is gone.
func newScope(t *tree, folder string) (*scope, error) {
	sc := &scope{t: t, folder: folder, then: map[int64]string{}, ctx: bg, budget: maxSteps}
	if folder == "" {
		return sc, nil
	}
	p, alive, err := t.path(folder)
	if err != nil {
		return nil, err
	}
	if !alive {
		return nil, api.Errorf(api.CodeNotFound, "The folder this access covers was deleted.")
	}
	sc.path = p
	for id := folder; id != api.RootID; {
		n, _, err := t.stored(id)
		if err != nil {
			return nil, err
		}
		sc.since = max(sc.since, n.Rev)
		id = n.Parent
	}
	return sc, nil
}

// keepInside limits the scope to the times when its folder was inside these, and
// fails with not_found when it is not inside them now.
func (sc *scope) keepInside(folders []string) error {
	for _, id := range folders {
		if id == sc.folder {
			continue
		}
		o, err := newScope(sc.t, id)
		if err != nil {
			return err
		}
		if !o.sees(sc.path) {
			return api.Errorf(api.CodeNotFound, "The folder this access covers was moved out of the folder it came from.")
		}
		sc.outer = append(sc.outer, o)
	}
	return nil
}

// veil takes out of an entry the id of one that the caller cannot see.
func (sc *scope) veil(e *api.Entry) error {
	if sc.folder == "" || e.CopyOf == "" {
		return nil
	}
	p, died, err := sc.t.last(e.CopyOf)
	if err != nil {
		return err
	}
	ok, err := sc.has(e.CopyOf, p, died)
	if !ok {
		e.CopyOf = ""
	}
	return err
}

// veilAnswer does the same with what a commit is told. The commit has happened,
// so when the caller cannot be looked at again, the ids go.
func (d *Drive) veilAnswer(ctx context.Context, result *api.CommitResult, refused error) {
	var entries []*api.Entry
	add := func(e *api.Entry) {
		if e != nil && e.CopyOf != "" {
			entries = append(entries, e)
		}
	}
	for i := range result.Results {
		add(&result.Results[i].Entry)
		add(result.Results[i].Copy)
	}
	var refusal *api.Error
	if errors.As(refused, &refusal) {
		add(refusal.Current)
	}
	if len(entries) == 0 {
		return
	}
	if err := d.view(ctx, func(a access) error {
		for _, e := range entries {
			if err := a.veil(e); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		for _, e := range entries {
			e.CopyOf = ""
		}
	}
}

// sees reports whether a current path is inside.
func (sc *scope) sees(p string) bool { return names.Within(p, sc.path) }

// has reports whether an entry that is at p, or was until the seq died, is
// inside. One that is gone from a draft may have left the folder on the drive.
func (sc *scope) has(id, p string, died int64) (bool, error) {
	if p == "" || died == 0 {
		return p != "" && sc.sees(p), nil
	}
	if died > 0 && died <= sc.start {
		return false, nil
	}
	if sc.main != nil {
		if _, known, err := sc.main.node(id); err != nil {
			return false, err
		} else if known {
			if in, err := sc.main.below(id, sc.folder); err != nil || !in {
				return false, err
			}
		}
	}
	if sc.folder == "" {
		return true, nil
	}
	if _, running, err := sc.t.top(id); err != nil {
		return false, err
	} else if running { // that commit is not written yet, and changes only what is inside
		return sc.saw(p, died-1)
	}
	return sc.sawGo(id, died)
}

// at is where the folder was after a seq, or false when it was not there.
func (sc *scope) at(seq int64) (string, bool, error) {
	if sc.folder == "" || seq >= sc.since {
		return sc.path, true, nil
	}
	p, ok := sc.then[seq]
	if !ok {
		var err error
		var alive bool
		if p, alive, err = sc.t.q.tree(sc.t.drive, seq).path(sc.folder); err != nil {
			return "", false, err
		}
		if !alive {
			p = ""
		}
		for _, o := range sc.outer { // before it came there, the folder was not for this caller
			if p == "" {
				break
			}
			if above, there, err := o.at(seq); err != nil {
				return "", false, err
			} else if !there || !names.Within(p, above) {
				p = ""
			}
		}
		sc.then[seq] = p
	}
	return p, p != "", nil
}

// saw reports whether a path was inside after a seq.
func (sc *scope) saw(p string, seq int64) (bool, error) {
	if sc.folder == "" {
		return true, nil
	}
	folder, ok, err := sc.at(seq)
	return ok && p != "" && names.Within(p, folder), err
}
