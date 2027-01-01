package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

// updateStep is about how many changes of the drive one transaction brings into
// a draft. Nobody else can write for so long, two seconds or so. A draft also
// meets what the drive had only between two steps, so that they should be few.
var updateStep = 10_000

func (a *Account) UpdateDraft(ctx context.Context, draft string) (api.DraftReview, error) {
	if err := a.update(ctx, draft, 0, ""); err != nil {
		return api.DraftReview{}, err
	}
	return a.ReviewDraft(ctx, draft)
}

// update brings a draft up to its drive, until it is at most that many commits behind.
func (a *Account) update(ctx context.Context, draft string, behind int64, opening string) error {
	for {
		var left int64
		if err := a.s.merging(ctx, func(t *txn, merges merges) error {
			c, err := a.caller(t.conn)
			if err != nil {
				return err
			}
			d, in, err := t.drafted(c, draft)
			if err != nil {
				return err
			}
			if !in.write {
				return readOnly()
			}
			if err := a.s.checkDraftOpening(t.conn, d, opening); err != nil {
				return err
			}
			left, err = a.s.updateDraft(t, in, merges, updateStep)
			return err
		}); err != nil {
			return err
		}
		if left <= behind {
			return nil
		}
	}
}

// catchingUp runs fn again whenever a draft had to be updated before its caller
// may see it. The update is the server's own, so read access is enough.
func (s *Store) catchingUp(ctx context.Context, fn func() error) error {
	for {
		err := fn()
		var b behind
		if !errors.As(err, &b) {
			return err
		}
		for left := int64(1); left > 0; {
			if err := s.merging(ctx, func(t *txn, m merges) error {
				f, err := t.fork(b.draft)
				if err != nil {
					return err
				}
				in := access{tree: t.tree(b.draft, forever)}
				if _, err := t.get(`SELECT name, seq FROM drives WHERE n = ?`, []any{b.draft}, &in.name, &in.seq); err != nil {
					return err
				}
				if in.scope, err = newScope(in.tree, f.folder); err != nil {
					return err
				}
				left, err = s.updateDraft(t, in, m, updateStep)
				return err
			}); err != nil {
				return err
			}
		}
	}
}

// merges is what was merged outside the transaction so far, and what still has to be.
type merges struct {
	done map[mergeKey]merged
	here bool // do the rest inside
}

// needMerges leaves the transaction to merge several files outside it.
type needMerges []*needMerge

func (needMerges) Error() string   { return "this draft has to merge first" }
func (n needMerges) Unwrap() error { return n[0] }

// merging runs fn in a write transaction, again whenever it needed content merged.
func (s *Store) merging(ctx context.Context, fn func(t *txn, m merges) error) error {
	m := merges{done: map[mergeKey]merged{}}
	for try := 0; ; try++ {
		m.here = try >= 8
		err := s.write(ctx, func(t *txn) error { return fn(t, m) })
		var need needMerges
		if !errors.As(err, &need) {
			return err
		}
		for _, n := range need {
			if m.done[n.key], err = s.merge(ctx, n); err != nil {
				return s.fault(err)
			}
		}
	}
}

// update is one step of bringing what happened on a drive into a draft of it.
// The draft gets the state in plan, which starts as what it has.
type update struct {
	*commit
	was, is *tree // the drive as the draft has it, and as it will
	plan    *tree
	name    string // of the draft, for names of files that were in the way
	open    map[string]conflict
	drafted map[string]bool // what someone changed in the draft
	renamed []draftConflictName
	made    []node            // conflict copies
	settled []string          // files that no longer have one
	took    []string          // what the draft has from folders that are gone on the drive
	became  map[string]string // folders of the draft that are now one with another
	folder  string            // that the draft covers, empty for the whole drive
	left    []string          // what the drive took out of it
	stay    []node            // what the draft wrote in files that left
	need    needMerges

	reviewChanged bool // an edit on the drive affected a change under review
}

// updateDraft brings in about that many changes, or all when step is 0, and
// returns how many commits are left.
func (s *Store) updateDraft(t *txn, in access, m merges, step int) (int64, error) {
	draft := in.tree.drive
	f, err := t.fork(draft)
	if err != nil {
		return 0, err
	}
	var synced, seq int64
	var drive string
	if _, err := t.get(`SELECT f.synced, p.seq, p.name FROM drafts f JOIN drives p ON p.n = f.parent WHERE f.n = ?`, []any{draft}, &synced, &seq, &drive); err != nil {
		return 0, err
	}
	if synced == seq {
		return 0, nil
	}
	upTo := seq
	var last int64
	if step > 0 {
		if more, err := t.get(`SELECT seq FROM changes WHERE drive = ? AND seq > ? ORDER BY seq, n LIMIT 1 OFFSET ?`, []any{f.parent, synced, step}, &last); err != nil {
			return 0, err
		} else if more {
			upTo = max(last-1, synced+1)
		}
	}
	if f.folder != "" && upTo < seq { // it may be gone for a while
		if _, there, err := t.tree(f.parent, upTo).path(f.folder); err != nil {
			return 0, err
		} else if !there {
			upTo = seq
		}
	}
	u := &update{
		commit: &commit{
			s: s, t: t, tree: in.tree, scope: in.scope, drive: draft, holder: "merge", seq: in.seq + 1, actor: api.Actor{Name: drive}, now: s.now().UTC(),
			merges: m.done, mergeHere: m.here, small: map[string][]byte{}, lists: map[string][]string{}, updating: true,
		},
		was: t.tree(f.parent, synced), is: t.tree(f.parent, upTo), plan: t.tree(draft, forever), name: in.name,
		drafted: map[string]bool{}, became: map[string]string{}, folder: f.folder,
	}
	if f.folder != "" {
		if _, there, err := u.is.path(f.folder); err != nil {
			return 0, err
		} else if !there {
			return 0, api.Errorf(api.CodeNotFound, "The folder that this draft covers was deleted on the drive. Bring it back there with bonito restore, then try again.")
		}
	}
	if err := u.run(synced, upTo); err != nil {
		return 0, err
	}
	if len(u.log) > 0 || u.reviewChanged {
		if err := s.clearDraftAsk(t, draft, len(u.log) == 0); err != nil {
			return 0, err
		}
	}
	if err := t.exec(`UPDATE drafts SET synced = ? WHERE n = ?`, upTo, draft); err != nil {
		return 0, err
	}
	if len(u.log) > 0 {
		if err := u.write(fmt.Sprintf("Brought in what happened on %s up to commit %d", drive, upTo), nil, nil); err != nil {
			return 0, err
		}
		t.onCommit(func() { s.hub.moved(draft, u.seq) })
	}
	// The numbers of a drive can jump, so the commits are counted.
	var left int64
	if _, err := t.get(`SELECT COUNT(*) FROM commits WHERE drive = ? AND seq > ?`, []any{f.parent, upTo}, &left); err != nil {
		return 0, err
	}
	if left == 0 {
		if upTo < seq {
			if err := t.exec(`UPDATE drafts SET synced = ? WHERE n = ?`, seq, draft); err != nil {
				return 0, err
			}
		}
		return 0, t.tidy(draft)
	}
	return left, nil
}

func (q *conn) ids(text string, args ...any) ([]string, error) {
	var ids []string
	err := q.each(text, args, func(rows *sql.Rows) (bool, error) {
		var id string
		err := rows.Scan(&id)
		ids = append(ids, id)
		return true, err
	})
	return ids, err
}

func (u *update) run(synced, upTo int64) error {
	mine, err := u.t.ids(`SELECT id FROM drafted WHERE drive = ?`, u.drive)
	if err != nil {
		return err
	}
	for _, id := range mine {
		u.drafted[id] = true
	}
	if u.open, err = u.t.conflicts(u.tree); err != nil {
		return err
	}
	changed, err := u.t.ids(`SELECT DISTINCT id FROM changes WHERE drive = ? AND seq > ? AND seq <= ?`, u.was.drive, synced, upTo)
	if err != nil {
		return err
	}
	if u.folder != "" { // these may leave with a folder
		for id := range u.drafted {
			if away, err := u.away(id); err != nil {
				return err
			} else if away {
				changed = append(changed, id)
			}
		}
	}
	slices.Sort(changed)
	if err := u.bring(changed); err != nil {
		return err
	}
	if len(u.need) > 0 {
		return u.need
	}
	return u.apply()
}

// away reports whether the drive has, or had last, an entry outside the folder
// that the draft covers. Nothing about it may reach the draft, or the other way
// around.
func (u *update) away(id string) (bool, error) {
	if u.folder == "" {
		return false, nil
	}
	if _, alive, err := u.is.path(id); err != nil {
		return false, err
	} else if _, before, err := u.was.path(id); err != nil || !alive && !before { // gone long ago, or never there
		return false, err
	}
	in, err := u.is.below(id, u.folder)
	return !in, err
}

// covers reports whether an entry of the plan is in the folder of the draft.
func (u *update) covers(id string) (bool, error) {
	if u.folder == "" {
		return true, nil
	}
	return u.plan.below(id, u.folder)
}

// leave lets an entry of the draft go where the drive put it. What the draft wrote in it
// stays, as a file of its own.
func (u *update) leave(is, was, now node, here bool) {
	if here && now.Kind == api.File && now.CID != was.CID {
		now.ID, now.CopyOf = newID("ent"), ""
		u.stay = append(u.stay, now)
	}
	u.left = append(u.left, is.ID)
}

// theirs is an entry as the drive now has it, on its way into the draft.
type theirs struct {
	node
	news bool // more than a new name in the same folder, so that it brings its folder back
}

// bring puts what the drive did to some entries into the plan.
func (u *update) bring(ids []string) error {
	var coming, edits []theirs // edits have a place that the draft chose
	var buried []node          // gone on the drive, and in the draft with a folder that may come back
	seen, back := map[string]bool{}, map[string]bool{}
	come := func(n theirs) {
		coming = append(coming, n)
		seen[n.ID], back[n.ID] = true, true
	}
	// inside looks at everything in a folder that comes or goes.
	inside := func(folder string) error {
		for _, t := range []*tree{u.is, u.tree} {
			all := map[string]node{}
			if err := within(folder, t.all, all); err != nil {
				return err
			}
			ids = append(ids, slices.Sorted(maps.Keys(all))...)
		}
		return nil
	}
	gone, goes := []node{}, map[string]bool{} // folders
	for _, id := range slices.Clone(ids) {
		is, alive, err := u.is.state(id)
		if err != nil {
			return err
		}
		if alive || is.Kind != api.Folder {
			continue
		}
		was, before, err := u.was.state(id)
		if err != nil {
			return err
		}
		if before && (is.Deleted || is.Parent != was.Parent) {
			now, _, err := u.tree.state(id)
			if err != nil {
				return err
			}
			if goes[id] = true; now.ID != "" {
				gone = append(gone, now)
			}
			if err := inside(id); err != nil {
				return err
			}
		}
	}
	for i := 0; i < len(ids); i++ {
		id := ids[i]
		if u.drafted[id] {
			u.reviewChanged = true
		}
		if seen[id] || goes[id] {
			continue
		}
		seen[id] = true
		is, alive, err := u.is.state(id)
		if err != nil {
			return err
		}
		was, before, err := u.was.state(id)
		if err != nil {
			return err
		}
		now, here, err := u.tree.state(id)
		if err != nil {
			return err
		}
		if !before && !now.Deleted && now.ID != "" {
			if was, err = u.common(was, id); err != nil {
				return err
			}
		}
		away, err := u.away(id)
		if err != nil {
			return err
		}
		if away && u.drafted[id] {
			u.leave(is, was, now, here)
			if !alive {
				if here {
					now.Deleted = true
					u.plan.put(now)
				} else if now.ID != "" && !now.Deleted {
					buried = append(buried, now)
				}
				continue
			}
		}
		var next theirs
		switch {
		case !alive && !here:
			if now.ID != "" && !now.Deleted && (is.Deleted || is.Parent != now.Parent) {
				buried = append(buried, now)
			}
			continue
		case !alive && !before: // it was not there before either
			continue
		case !alive && (is.Deleted || is.Parent != was.Parent):
			if !u.drafted[id] || now.sameContent(was) {
				now.Deleted = true
				u.plan.put(now)
			}
			if err := u.close(id, was); err != nil {
				return err
			}
			continue
		case !alive: // it went with a folder
			if along, err := u.along(now, goes); err != nil {
				return err
			} else if along {
				continue
			}
			n, _, err := u.combine(was, is, now) // the draft took it out before
			if err != nil {
				return err
			}
			u.plan.put(n)
			u.took = append(u.took, id)
			continue
		case !away && now.Deleted && u.drafted[id] && !was.Deleted && was.ID != "" && (is.Kind == api.Folder || is.sameContent(now) || before && is.sameContent(was)): // no more than moved since the draft deleted it
			continue
		case away, !here, !u.drafted[id]:
			if err := u.close(id, was); err != nil {
				return err
			}
			next = theirs{is, away || !before || is.Parent != was.Parent || is.Kind == api.File && !is.sameContent(was)}
			come(next)
		default:
			n, own, err := u.combine(was, is, now)
			if err != nil {
				return err
			}
			next = theirs{n, is.Parent != was.Parent && n.Parent == is.Parent}
			if own {
				edits = append(edits, next)
			} else {
				come(next)
			}
		}
		if is.Kind == api.Folder && (!before || !here) {
			if err := inside(id); err != nil {
				return err
			}
		}
		for up := next.Parent; next.news && up != api.RootID; {
			if _, here, err := u.tree.state(up); err != nil {
				return err
			} else if here {
				break
			}
			is, _, err := u.is.state(up)
			if err != nil {
				return err
			}
			if !back[up] {
				come(theirs{is, true})
				if err := inside(up); err != nil {
					return err
				}
			}
			up = is.Parent
		}
	}
	for _, n := range buried {
		if along, err := u.along(n, back); err != nil {
			return err
		} else if along {
			n.Deleted = true
			u.plan.put(n)
		}
	}
	// What only got another name in a folder that the draft deleted stays away.
	var stays func(id string) (bool, error)
	stays = func(id string) (bool, error) {
		if id == api.RootID || !back[id] {
			_, here, err := u.tree.state(id)
			return here || id == api.RootID, err
		}
		n, _, err := u.is.node(id)
		if err != nil {
			return false, err
		}
		return stays(n.Parent)
	}
	var kept []theirs
	for _, n := range coming {
		if ok, err := stays(n.Parent); err != nil {
			return err
		} else if ok {
			kept = append(kept, n)
		}
	}
	return u.settle(kept, edits, gone)
}

// along reports whether an entry of the draft is in one of these folders.
func (u *update) along(n node, folders map[string]bool) (bool, error) {
	for id := n.Parent; id != api.RootID; {
		if folders[id] {
			return true, nil
		}
		above, _, err := u.tree.node(id)
		if err != nil {
			return false, err
		}
		id = above.Parent
	}
	return false, nil
}

// common finds the last version of a file on the drive that the draft had too.
func (u *update) common(was node, id string) (node, error) {
	f, err := u.t.fork(u.drive)
	if err != nil {
		return was, err
	}
	var rev int64
	if ok, err := u.t.get(`SELECT p.seq FROM changes p INDEXED BY changes_id WHERE p.drive = ? AND p.id = ? AND p.seq <= ? AND p.until > p.seq
		AND (p.seq <= ? OR EXISTS (SELECT 1 FROM changes d INDEXED BY changes_id WHERE d.drive = ? AND d.id = p.id AND d.cid = p.cid)) ORDER BY p.seq DESC LIMIT 1`,
		[]any{f.parent, id, u.was.seq, f.seq, u.drive}, &rev); err != nil || !ok {
		return was, err
	}
	n, _, err := u.t.version(f.parent, id, rev)
	n.Parent, n.Name, n.Deleted, n.Path = was.Parent, was.Name, was.Deleted, was.Path
	return n, err
}

// combine merges what both did to one entry, and says whether its place is the
// choice of the draft.
func (u *update) combine(was, is, now node) (next node, own bool, err error) {
	next = now
	if now.Parent == was.Parent {
		next.Parent = is.Parent
	}
	if now.Name == was.Name {
		next.Name = is.Name
	}
	own = !next.samePlace(is)
	if is.Kind == api.Folder {
		return next, own, nil
	}
	base := was
	open, isOpen := u.open[is.ID]
	if isOpen && now.CID != was.CID {
		if is.sameContent(was) {
			return next, own, nil
		}
		old, ok, err := u.t.version(u.was.drive, is.ID, open.base)
		if err != nil {
			return next, own, err
		}
		if ok {
			base = old
		}
	}
	if now.Exec == was.Exec {
		next.Exec = is.Exec
	}
	if is.CID == base.CID || is.CID == now.CID {
		return next, own, u.close(is.ID, was)
	}
	theirs := is
	theirs.Name, theirs.Path = next.Name, next.Name
	m, err := u.merged(theirs, base, now)
	var need *needMerge
	if errors.As(err, &need) {
		u.need = append(u.need, need)
		return next, own, nil
	}
	if err != nil {
		return next, own, err
	}
	if m.clear {
		for hash, data := range m.small {
			u.small[hash] = data
		}
		if cid := api.ContentID(m.size, m.blocks); cid != now.CID {
			next.Size, next.CID, next.ModTime = m.size, cid, is.ModTime
			u.lists[cid] = m.blocks
		}
		return next, own, u.close(is.ID, was)
	}
	return next, own, u.disagree(is, was, base, m.why)
}

// close ends a conflict, if there is one. Its copy goes unless someone made
// something of it.
func (u *update) close(id string, was node) error {
	open, ok := u.open[id]
	if !ok {
		return nil
	}
	u.settled = append(u.settled, id)
	if open.copy.CID != was.CID {
		return nil
	}
	if touched, err := u.t.touched(u.drive, open.copy.ID, forever); err != nil || touched {
		return err
	}
	open.copy.Deleted = true
	u.plan.put(open.copy)
	return nil
}

// touched reports whether someone, and not an update, changed an entry in a draft up to a seq.
func (q *conn) touched(draft int64, id string, upTo int64) (bool, error) {
	n := 0
	return q.get(`SELECT 1 FROM changes c INDEXED BY changes_id JOIN commits k ON k.drive = c.drive AND k.seq = c.seq WHERE c.drive = ? AND c.id = ? AND c.seq <= ? AND k.user <> '' LIMIT 1`, []any{draft, id, upTo}, &n)
}

// disagree keeps what the drive says about a file beside it.
func (u *update) disagree(is, was, base node, why string) error {
	c := is
	c.CopyOf, c.ID = is.ID, newID("ent")
	if open, ok := u.open[is.ID]; ok && open.copy.sameContent(was) {
		c.ID, c.Parent, c.Name = open.copy.ID, open.copy.Parent, open.copy.Name // nobody changed it, so it can say the newer thing
	}
	u.made = append(u.made, c)
	return u.t.exec(`INSERT INTO conflicts (drive, id, copy, base, reason) VALUES (?, ?, ?, ?, ?) ON CONFLICT DO UPDATE SET copy = excluded.copy, base = excluded.base, reason = excluded.reason`,
		u.drive, is.ID, c.ID, base.Rev, why)
}

// settle gives everything its place. First all that moves lets go of its old
// place, then the drive's entries get theirs, and those of the draft what is left.
func (u *update) settle(coming, edits []theirs, gone []node) error {
	for _, n := range gone {
		n.Deleted = true
		u.plan.put(n)
	}
	all := slices.Concat(coming, edits)
	var err error
	for _, n := range all {
		if err := u.float(n.node); err != nil {
			return err
		}
	}
	var taking []node
	for _, n := range coming {
		taking = append(taking, n.node)
	}
	if err := u.takeAll(taking); err != nil {
		return err
	}
	for _, n := range edits {
		if err := u.squeeze(n.node); err != nil {
			return err
		}
	}
	if err := u.untangle(all); err != nil {
		return err
	}
	if len(gone) > 0 || u.folder != "" {
		if err := u.rehome(); err != nil {
			return err
		}
	}
	for _, n := range u.stay {
		if n.Parent, err = u.home(n.Parent); err != nil {
			return err
		}
		if err := u.squeeze(n); err != nil {
			return err
		}
	}
	for _, c := range u.made {
		if err := u.beside(c); err != nil {
			return err
		}
	}
	return nil
}

// float frees the place of an entry that is about to get another one.
func (u *update) float(n node) error {
	now, ok, err := u.plan.node(n.ID)
	if err != nil || !ok || now.Deleted || now.samePlace(n) {
		return err
	}
	now.Deleted = true
	u.plan.put(now)
	return nil
}

// takeAll gives entries of the drive their places, and then what was there others.
func (u *update) takeAll(all []node) error {
	var loose []node
	for _, n := range all {
		out, err := u.take(n)
		if err != nil {
			return err
		}
		loose = append(loose, out...)
	}
	for _, n := range loose {
		if err := u.squeeze(n); err != nil {
			return err
		}
	}
	return nil
}

// take puts an entry of the drive where the drive has it. What the draft had
// there is returned without a place, or becomes one with it.
func (u *update) take(n node) ([]node, error) {
	other, taken, err := u.plan.child(n.Parent, n.Name)
	if err != nil {
		return nil, err
	}
	var loose []node
	if taken && other.ID != n.ID {
		_, known, err := u.is.stored(other.ID)
		if err != nil {
			return nil, err
		}
		gone := other
		gone.Deleted = true
		u.plan.put(gone)
		switch {
		case known || other.Kind != n.Kind || n.Kind == api.File && !other.sameContent(n):
			loose = append(loose, other)
		case n.Kind == api.Folder:
			u.became[other.ID] = n.ID
			children, err := u.children(other.ID)
			if err != nil {
				return nil, err
			}
			for _, child := range children {
				child.Parent = n.ID
				held := child
				held.Deleted = true
				u.plan.put(held)
				loose = append(loose, child)
			}
		}
	}
	u.plan.put(n)
	return loose, nil
}

// children lists a folder of the plan.
func (u *update) children(folder string) ([]node, error) {
	all, err := u.plan.all(folder)
	if err != nil {
		return nil, err
	}
	all = slices.DeleteFunc(all, func(n node) bool { _, planned := u.plan.fresh[n.ID]; return planned })
	for _, n := range u.plan.fresh {
		if n.Parent == folder && !n.Deleted {
			all = append(all, n)
		}
	}
	slices.SortFunc(all, func(a, b node) int { return strings.Compare(a.Name+"\x00"+a.ID, b.Name+"\x00"+b.ID) })
	return all, nil
}

// squeeze puts an entry of the draft where it should be, under another name when
// that is taken.
func (u *update) squeeze(n node) error {
	for into, ok := u.became[n.Parent]; ok; into, ok = u.became[n.Parent] {
		n.Parent = into
	}
	name := n.Name
	for i := 1; ; i++ {
		other, taken, err := u.plan.child(n.Parent, n.Name)
		if err != nil {
			return err
		}
		if !taken || other.ID == n.ID {
			if i > 1 {
				u.renamed = append(u.renamed, draftConflictName{n.ID, name, u.name, i - 1})
			}
			u.plan.put(n)
			return nil
		}
		if _, known, err := u.is.stored(n.ID); err != nil {
			return err
		} else if !known && i == 1 && other.Kind == n.Kind {
			if n.Kind == api.File && other.sameContent(n) {
				return nil
			}
			if n.Kind == api.Folder {
				u.became[n.ID] = other.ID
				children, err := u.children(n.ID)
				if err != nil {
					return err
				}
				for _, child := range children {
					held := child
					held.Deleted = true
					u.plan.put(held)
					child.Parent = other.ID
					if err := u.squeeze(child); err != nil {
						return err
					}
				}
				return nil
			}
		}
		n.Name = names.Conflict(name, u.name, u.now.Format(time.DateOnly), i)
	}
}

// untangle finds folders that ended up inside themselves, and puts them where
// the drive has them.
func (u *update) untangle(all []theirs) error {
	for _, n := range all {
		for {
			ring, err := u.ring(n.ID)
			if err != nil {
				return err
			}
			if ring == nil {
				break
			}
			fixed := false
			for _, id := range ring {
				now, _, err := u.plan.node(id)
				if err != nil {
					return err
				}
				is, there, err := u.is.stored(id)
				if err != nil {
					return err
				}
				if !there || is.Deleted || is.samePlace(now) {
					continue
				}
				held := now
				held.Deleted = true
				u.plan.put(held)
				now.Parent, now.Name = is.Parent, is.Name
				if err := u.takeAll([]node{now}); err != nil {
					return err
				}
				fixed = true
				break
			}
			if !fixed {
				return fmt.Errorf("draft %d: folders %v are inside each other", u.drive, ring)
			}
		}
	}
	return nil
}

// ring returns the folders that an entry is caught in a circle with, if any.
func (u *update) ring(id string) ([]string, error) {
	var way []string
	for id != api.RootID {
		if i := slices.Index(way, id); i >= 0 {
			return way[i:], nil
		}
		way = append(way, id)
		n, ok, err := u.plan.node(id)
		if err != nil || !ok {
			return nil, err
		}
		id = n.Parent
	}
	return nil, nil
}

// within collects everything below a folder.
func within(folder string, list func(folder string) ([]node, error), into map[string]node) error {
	children, err := list(folder)
	if err != nil {
		return err
	}
	for _, n := range children {
		if into[n.ID] = n; n.Kind == api.Folder {
			if err := within(n.ID, list, into); err != nil {
				return err
			}
		}
	}
	return nil
}

// all lists a folder.
func (t *tree) all(folder string) ([]node, error) {
	var all []node
	for after := ""; ; {
		batch, err := t.children(folder, after, 1024)
		if err != nil {
			return nil, err
		}
		if all = append(all, batch...); len(batch) < 1024 {
			return all, nil
		}
		after = batch[len(batch)-1].Name
	}
}

// rehome keeps what the draft did inside folders that the drive deleted, or
// took out of the folder that the draft covers. It goes into new folders with
// the same names.
func (u *update) rehome() error {
	var all []node
	for _, id := range slices.Sorted(maps.Keys(u.drafted)) {
		n, ok, err := u.plan.node(id)
		if err != nil {
			return err
		}
		if !ok || n.Deleted {
			continue
		}
		if _, here, err := u.tree.state(id); err != nil {
			return err
		} else if !here {
			continue
		}
		if kept, err := u.kept(n); err != nil {
			return err
		} else if !kept {
			continue
		}
		if away, err := u.away(id); err != nil {
			return err
		} else if away {
			continue
		}
		for id := n.Parent; id != api.RootID && id != u.folder; {
			above, _, err := u.plan.node(id)
			if err != nil {
				return err
			}
			if above.Deleted {
				if is, alive, err := u.is.state(id); err != nil {
					return err
				} else if is.ID != "" && !alive {
					all = append(all, n)
				}
				break
			}
			if away, err := u.away(id); err != nil {
				return err
			} else if away {
				all = append(all, n)
				break
			}
			if along, err := u.kept(above); err != nil {
				return err
			} else if along && u.drafted[id] {
				break
			}
			id = above.Parent
		}
	}
	for _, n := range all {
		parent, err := u.home(n.Parent)
		if err != nil {
			return err
		}
		held := n
		held.Deleted = true
		u.plan.put(held)
		n.Parent = parent
		if err := u.squeeze(n); err != nil {
			return err
		}
	}
	return nil
}

// kept reports whether the draft made something of an entry that outlives the
// folder it is in. A new place does not outlive the entry itself.
func (u *update) kept(n node) (bool, error) {
	was, before, err := u.was.state(n.ID)
	if err != nil || !before || n.Kind == api.File && !n.sameContent(was) {
		return true, err
	}
	_, alive, err := u.is.state(n.ID)
	return alive && n.Parent != was.Parent, err
}

// home returns a folder of the plan, or a new one like it if it is gone.
func (u *update) home(id string) (string, error) {
	if into, ok := u.became[id]; ok {
		return u.home(into)
	}
	if id == api.RootID {
		return id, nil
	}
	_, alive, err := u.plan.path(id)
	if err != nil {
		return "", err
	}
	from := u.plan
	if alive {
		if covered, err := u.covers(id); err != nil || covered {
			return id, err
		}
		from = u.tree // its place and name on the drive are not for the draft
	}
	if u.folder != "" {
		if in, err := from.below(id, u.folder); err != nil || !in {
			return u.folder, err
		}
	}
	gone, _, err := from.node(id)
	if err != nil {
		return "", err
	}
	parent, err := u.home(gone.Parent)
	if err != nil {
		return "", err
	}
	name := gone.Name
	for i := 1; ; i++ {
		n, taken, err := u.plan.child(parent, name)
		if err != nil {
			return "", err
		}
		if taken && n.Kind == api.Folder {
			return n.ID, nil
		}
		if !taken {
			n = node{Entry: api.Entry{ID: newID("ent"), Parent: parent, Name: name, Kind: api.Folder, ModTime: u.now}}
			if i > 1 {
				u.renamed = append(u.renamed, draftConflictName{n.ID, gone.Name, u.name, i - 1})
			}
			u.plan.put(n)
			return n.ID, nil
		}
		name = names.Conflict(gone.Name, u.name, u.now.Format(time.DateOnly), i)
	}
}

// beside puts a conflict copy next to its file.
func (u *update) beside(c node) error {
	if now, exists, err := u.plan.node(c.ID); err != nil {
		return err
	} else if exists {
		now.Size, now.CID, now.Exec, now.ModTime = c.Size, c.CID, c.Exec, c.ModTime
		u.plan.put(now)
		return nil
	}
	n, _, err := u.plan.node(c.CopyOf)
	if err != nil {
		return err
	}
	c.Parent = n.Parent
	who := c.Actor.Label
	if who == "" {
		who = c.Actor.Name
	}
	for i := 1; ; i++ {
		c.Name = names.Conflict(n.Name, who, u.now.Format(time.DateOnly), i)
		if _, taken, err := u.plan.child(c.Parent, c.Name); err != nil {
			return err
		} else if !taken {
			u.renamed = append(u.renamed, draftConflictName{c.ID, n.Name, who, i})
			u.plan.put(c)
			return nil
		}
	}
}

type draftConflictName struct {
	id, name, who string
	number        int
}

// Shorten generated names only once the folders have their final places.
// Earlier, a folder can even be inside itself until untangle runs.
func (u *update) shortenConflicts() error {
	day := u.now.Format(time.DateOnly)
	for _, r := range u.renamed {
		n := u.plan.fresh[r.id]
		if n.Deleted || n.Name != names.Conflict(r.name, r.who, day, r.number) {
			continue
		}
		folder, live, err := u.plan.path(n.Parent)
		if err != nil {
			return err
		}
		if !live {
			continue
		}
		if n.Kind == api.Folder {
			// Count the longest suffix against the same path budget.
			suffix, err := u.longestSuffix(n.ID)
			if err != nil {
				return err
			}
			folder = strings.TrimPrefix(folder+suffix, "/")
		}
		for i := r.number; ; i++ {
			cut, ok := names.ConflictIn(folder, r.name, r.who, day, i)
			if !ok {
				break // keep the usual name even if no shorter one fits
			}
			_, name := names.Split(cut)
			if _, taken, err := u.plan.child(n.Parent, name); err != nil {
				return err
			} else if !taken {
				n.Name = name
				u.plan.put(n)
				break
			}
		}
	}
	return nil
}

func (u *update) longestSuffix(folder string) (string, error) {
	children, err := u.children(folder)
	if err != nil {
		return "", err
	}
	var longest string
	for _, child := range children {
		suffix := "/" + child.Name
		if child.Kind == api.Folder {
			below, err := u.longestSuffix(child.ID)
			if err != nil {
				return "", err
			}
			suffix += below
		}
		if len(suffix) > len(longest) {
			longest = suffix
		}
	}
	return longest, nil
}

// apply writes the plan into the draft.
func (u *update) apply() error {
	if err := u.shortenConflicts(); err != nil {
		return err
	}
	var all []node
	for _, id := range slices.Sorted(maps.Keys(u.plan.fresh)) {
		n := u.plan.fresh[id]
		now, ok, err := u.tree.stored(id)
		if err != nil {
			return err
		}
		if !ok && n.Deleted || ok && n.Deleted == now.Deleted && n.samePlace(now) && (n.Kind == api.Folder || n.sameContent(now)) {
			continue
		}
		if !n.Deleted {
			if n.Path, _, err = u.plan.path(id); err != nil {
				return err
			}
		}
		all = append(all, n)
	}
	slices.SortFunc(all, func(a, b node) int { return strings.Compare(a.Path+"\x00"+a.ID, b.Path+"\x00"+b.ID) })
	left, err := u.arrange(all)
	if err != nil {
		return err
	}
	if len(left) > 0 {
		return fmt.Errorf("draft %d: cannot place %s", u.drive, left[0].Path)
	}
	for _, id := range u.settled {
		if err := u.t.exec(`DELETE FROM conflicts WHERE drive = ? AND id = ?`, u.drive, id); err != nil {
			return err
		}
	}
	for _, id := range u.left {
		if err := u.t.exec(`DELETE FROM drafted WHERE drive = ? AND id = ?`, u.drive, id); err != nil {
			return err
		}
	}
	for _, id := range u.took {
		if err := u.t.exec(`INSERT INTO drafted (drive, id, since) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, u.drive, id, u.seq); err != nil {
			return err
		}
	}
	for _, r := range u.log {
		if u.drafted[r.n.ID] {
			continue
		}
		n := u.tree.fresh[r.n.ID]
		is, there, err := u.is.state(n.ID)
		if err != nil {
			return err
		}
		if there != n.Deleted && (n.Deleted || is.samePlace(n) && (n.Kind == api.Folder || is.sameContent(n))) {
			continue
		}
		if err := u.t.exec(`INSERT INTO drafted (drive, id, since) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, u.drive, n.ID, u.seq); err != nil {
			return err
		}
	}
	return nil
}
