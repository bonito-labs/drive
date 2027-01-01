package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

var _ api.Drafts = (*Account)(nil)
var _ api.DraftAsker = (*Account)(nil)

// The open drafts of one drive: in all, those of one agent with everything it
// made, and how many of all are left to people.
var (
	maxDrafts      = 500
	maxAgentDrafts = 50
	peopleDrafts   = 100
)

// creator is who made a draft, as stored.
type creator struct {
	api.Actor
	Root   string        `json:"root,omitempty"` // of an agent
	Asked  *api.DraftAsk `json:"asked,omitempty"`
	Round  int64         `json:"round,omitempty"`
	Opened *int64        `json:"opened,omitempty"` // first round since the last drop, if different
}

// fork is where a draft began. It never changes.
type fork struct {
	parent, seq int64
	folder      string
}

func (q *conn) fork(drive int64) (fork, error) {
	if f, ok := q.forks[drive]; ok {
		return f, nil
	}
	var f fork
	ok, err := q.get(`SELECT parent, seq, folder FROM drafts WHERE n = ?`, []any{drive}, &f.parent, &f.seq, &f.folder)
	if err == nil && !ok {
		err = noDraft()
	}
	if err == nil {
		q.forks[drive] = f
	}
	return f, err
}

func noDraft() error {
	return api.Errorf(api.CodeNotFound, "There is no such draft. It may have been dropped, or it covers more than you may see.")
}

// span is a run of seqs, after one and up to another, and the drive whose log has them.
type span struct{ drive, after, upTo int64 }

// spans finds where the log of a drive is, oldest first. A draft begins with that of its drive.
func (q *conn) spans(drive, after, upTo int64) ([]span, error) {
	if drive > 0 {
		return []span{{drive, after, upTo}}, nil
	}
	f, err := q.fork(drive)
	if err != nil {
		return nil, err
	}
	var all []span
	if after < f.seq {
		all = append(all, span{f.parent, after, min(upTo, f.seq)})
	}
	if upTo > f.seq {
		all = append(all, span{drive, max(after, f.seq), upTo})
	}
	return all, nil
}

// driveAt is the drive whose log has a seq.
func (q *conn) driveAt(drive, seq int64) (int64, error) {
	if drive < 0 {
		f, err := q.fork(drive)
		if err != nil || seq <= f.seq {
			return f.parent, err
		}
	}
	return drive, nil
}

// own refuses to take back in a draft what was done on its drive.
func (q *conn) own(draft, seq int64) error {
	f, err := q.fork(draft)
	if err != nil {
		return err
	}
	user := ""
	if seq > f.seq {
		if _, err := q.get(`SELECT user FROM commits WHERE drive = ? AND seq = ?`, []any{draft, seq}, &user); err != nil {
			return err
		}
	}
	if user == "" {
		return api.Errorf(api.CodeInvalid, "Commit %d was made on the drive, not in this draft. Undo it there, then update the draft.", seq)
	}
	return nil
}

// draftChanged notes what someone changed in a draft.
func (c *commit) draftChanged() error {
	ids := map[string]node{}
	for _, r := range c.log {
		ids[r.n.ID] = r.n
		if r.op == api.OpRestore && r.n.Kind == api.Folder { // what is in it comes back too
			if err := within(r.n.ID, c.tree.all, ids); err != nil {
				return err
			}
		}
	}
	for id := range ids {
		if err := c.t.exec(`INSERT INTO drafted (drive, id, since) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, c.drive, id, c.seq); err != nil {
			return err
		}
	}
	if err := c.s.clearDraftAsk(c.t, c.drive, false); err != nil {
		return err
	}
	return c.t.exec(`UPDATE drafts SET changed = ? WHERE n = ?`, c.now.UnixNano(), c.drive)
}

// draftAccess is what someone may do in a draft: what they may do on its drive,
// or what a token for just this draft allows.
func (q *conn) draftAccess(c caller, draft int64) (access, error) {
	a := access{tree: q.tree(draft, forever), holder: c.token.ID, actor: c.actor()}
	f, err := q.fork(draft)
	if err != nil {
		return a, noDraft()
	}
	a.forked = f.seq
	ok, err := q.get(`SELECT d.name, d.seq, m.role, p.id FROM drives d JOIN drives p ON p.n = ? AND p.deleted IS NULL JOIN members m ON m.drive = p.n AND m.user = ?
		WHERE d.n = ? AND d.deleted IS NULL`, []any{f.parent, c.user.ID, draft}, &a.name, &a.seq, &a.role, &a.of)
	if err != nil {
		return a, err
	}
	g, granted := c.grant(draft)
	if !granted {
		g, granted = c.grant(f.parent)
	}
	if !ok || !granted {
		return a, noDraft()
	}
	a.write = g.write && a.role != api.Viewer
	folder, inside := f.folder, strings.Fields(g.inside)
	if g.drive != draft && g.folder != "" { // merging may bring in what this access must not see
		inside, g.folder = append(inside, g.folder), ""
	}
	if g.folder != "" && g.folder != folder {
		return a, api.Errorf(api.CodeNotFound, "This access covers one folder of a draft of more, which no longer works. Ask for a draft of the folder and access to that.")
	}
	if len(inside) > 0 {
		if folder == "" {
			return a, noDraft()
		}
		// In the draft it is there only after an update that knows of a move. A
		// folder that is new in the draft counts as where it is on the drive.
		drive, there := q.tree(f.parent, forever), folder
		for there != api.RootID {
			if _, ok, err := drive.node(there); err != nil {
				return a, err
			} else if ok {
				break
			}
			n, ok, err := a.tree.node(there)
			if err != nil || !ok {
				return a, noDraft()
			}
			there = n.Parent
		}
		for _, outer := range inside {
			covered, err := a.tree.below(folder, outer)
			if err != nil {
				return a, err
			}
			if _, ok, err := drive.node(outer); err != nil {
				return a, err
			} else if ok && covered {
				if covered, err = drive.below(there, outer); err != nil {
					return a, err
				}
			}
			if !covered {
				return a, noDraft()
			}
		}
	}
	if a.scope, err = newScope(a.tree, folder); err != nil {
		return a, err
	}
	if err := a.scope.keepInside(inside); err != nil {
		return a, err
	}
	if folder != "" && (g.drive == draft || len(inside) > 0) {
		if err := q.upToDate(f, draft); err != nil {
			return a, err
		}
		a.scope.main = q.tree(f.parent, forever)
	}
	if whole, ok := c.grant(f.parent); g.drive == draft && (!ok || whole.folder != "") {
		a.scope.start = f.seq
	}
	return a, q.tellApart(c, f.parent, draft, &a)
}

// behind says that a draft has to be updated before this caller may see it.
type behind struct{ draft int64 }

func (behind) Error() string { return "this draft has to be updated first" }

// maxBehind is how many changes of the drive are looked through on each access.
const maxBehind = 1000

// upToDate keeps someone limited to a folder from seeing in a draft what the
// drive has taken out of that folder since the draft was last updated.
func (q *conn) upToDate(f fork, draft int64) error {
	is := q.tree(f.parent, forever)
	if _, there, err := is.path(f.folder); err != nil {
		return err
	} else if !there {
		return noDraft()
	}
	var synced int64
	if _, err := q.get(`SELECT synced FROM drafts WHERE n = ?`, []any{draft}, &synced); err != nil {
		return err
	}
	var one int
	if far, err := q.get(`SELECT 1 FROM changes WHERE drive = ? AND seq > ? LIMIT 1 OFFSET ?`, []any{f.parent, synced, maxBehind}, &one); err != nil {
		return err
	} else if far {
		return behind{draft}
	}
	moved, err := q.ids(`SELECT DISTINCT id FROM changes WHERE drive = ? AND seq > ? AND op IN (?, ?)`, f.parent, synced, api.OpMove, api.OpRestore)
	if err != nil {
		return err
	}
	was := q.tree(f.parent, synced)
	for _, id := range moved {
		if in, err := is.below(id, f.folder); err != nil {
			return err
		} else if in {
			continue
		}
		if in, err := was.below(id, f.folder); err != nil {
			return err
		} else if in {
			return behind{draft}
		}
	}
	return nil
}

// labelled is the name of a draft that someone sees beside an older one of the same name.
func labelled(name, id string) string { return name + " ~" + id[len(id)-6:] }

// drafts returns the open drafts of a drive that a name may mean, oldest first.
func (q *conn) drafts(parent int64, name string) ([]driveRow, error) {
	var found []driveRow
	fold := names.Fold(name)
	err := q.each(`SELECT d.n, d.id, d.name FROM drafts f JOIN drives d ON d.n = f.n WHERE f.parent = ? AND d.deleted IS NULL ORDER BY d.n DESC`, []any{parent}, func(rows *sql.Rows) (bool, error) {
		var d driveRow
		err := rows.Scan(&d.n, &d.id, &d.name)
		if err == nil && (names.Fold(d.name) == fold || names.Fold(labelled(d.name, d.id)) == fold) {
			found = append(found, d)
		}
		return true, err
	})
	return found, err
}

// tellApart gives a draft its id in the name when the caller sees an older one
// with that name. Names are only unique among what each caller sees, or asking
// for one would tell that there is a draft the caller must not know of.
func (q *conn) tellApart(c caller, parent, draft int64, a *access) error {
	same, err := q.drafts(parent, a.name)
	if err != nil {
		return err
	}
	var id string
	for _, d := range same {
		if d.n == draft {
			id = d.id
		}
	}
	for _, d := range same {
		if d.n <= draft || names.Fold(d.name) != names.Fold(a.name) {
			continue
		}
		if _, err := q.access(c, d.n); err == nil {
			a.name = labelled(a.name, id)
			return nil
		} else if api.CodeOf(err) != api.CodeNotFound {
			return err
		}
	}
	return nil
}

// draft finds one by id, or by the name of its drive and its own.
func (q *conn) draft(c caller, name string) (driveRow, error) {
	d := driveRow{}
	var ok bool
	var err error
	if drive, draft, named := strings.Cut(name, "/"); named {
		parent, err := q.drive(c, drive)
		if err != nil {
			return d, err
		}
		same, err := q.drafts(parent.n, draft)
		if err != nil {
			return d, err
		}
		for _, row := range same {
			in, err := q.access(c, row.n)
			if err != nil && api.CodeOf(err) != api.CodeNotFound {
				return d, err
			}
			if err == nil && names.Fold(in.name) == names.Fold(draft) {
				return row, nil
			}
		}
	} else if ok, err = q.get(`SELECT n, id, name FROM drives WHERE id = ? AND n < 0 AND deleted IS NULL`, []any{name}, &d.n, &d.id, &d.name); err != nil {
		return d, err
	}
	if !ok {
		return d, noDraft()
	}
	_, err = q.access(c, d.n)
	return d, err
}

func isDraft(name string) bool { return strings.HasPrefix(name, "dft_") || strings.Contains(name, "/") }

// describe says what a draft is, to someone who may see it.
func (q *conn) describe(c caller, a access, id string) (api.Draft, error) {
	d := api.Draft{ID: id, Name: a.name, Seq: a.seq, Folder: a.path}
	var raw []byte
	var writer bool
	var created, changed int64
	if _, err := q.get(`
		SELECT f.creator, d.created, f.changed, p.id, COALESCE(m.role IN ('owner', 'editor'), 0),
			(SELECT COUNT(*) FROM commits k WHERE k.drive = f.parent AND k.seq > f.synced)
		FROM drafts f JOIN drives d ON d.n = f.n JOIN drives p ON p.n = f.parent
		LEFT JOIN members m ON m.drive = f.parent AND m.user = (CAST(f.creator AS TEXT) ->> '$.asked.by.user')
		WHERE f.n = ?`,
		[]any{a.tree.drive}, &raw, &created, &changed, &d.Drive, &writer,
		&d.Behind); err != nil {
		return d, err
	}
	d.Created, d.Worked = time.Unix(0, created).UTC(), time.Unix(0, changed).UTC()
	var by creator
	if err := json.Unmarshal(raw, &by); err != nil {
		return d, err
	}
	d.Creator, d.Round = by.Actor, by.Round
	if by.Asked != nil && by.Asked.Seq == a.seq && writer && mayAccept(c, a) == nil {
		d.Asked = by.Asked
	}
	return d, nil
}

func (a *Account) Drafts(ctx context.Context, drive string) ([]api.Draft, error) {
	drafts := []api.Draft{}
	err := a.s.read(ctx, func(q *conn) error {
		c, err := a.caller(q)
		if err != nil {
			return err
		}
		parent, err := q.drive(c, drive)
		if err != nil {
			return err
		}
		if parent.n < 0 {
			return noNesting()
		}
		type row struct {
			driveRow
			deleted sql.NullInt64
		}
		var all []row
		drafts = drafts[:0]
		if err := q.each(`SELECT d.n, d.id, d.name, d.deleted FROM drafts f JOIN drives d ON d.n = f.n WHERE f.parent = ? AND COALESCE(d.deleted, 2) <> ? ORDER BY f.n`,
			[]any{parent.n, purging}, func(rows *sql.Rows) (bool, error) {
				var r row
				err := rows.Scan(&r.n, &r.id, &r.name, &r.deleted)
				all = append(all, r)
				return true, err
			}); err != nil {
			return err
		}
		for _, r := range all {
			var d api.Draft
			if r.deleted.Valid {
				if d, err = q.dropped(c, r.driveRow, r.deleted.Int64); err != nil {
					return err
				}
				if d.ID == "" {
					continue
				}
			} else {
				access, err := q.access(c, r.n)
				if api.CodeOf(err) == api.CodeNotFound && err != nil {
					continue
				} else if err != nil {
					return err
				}
				if d, err = q.describe(c, access, r.id); err != nil {
					return err
				}
				changed, err := q.changed(access)
				if err != nil {
					return err
				}
				d.Changes = len(changed)
			}
			drafts = append(drafts, d)
		}
		return nil
	})
	return drafts, err
}

// dropped describes a draft that was dropped, to those who may bring it back.
func (q *conn) dropped(c caller, row driveRow, at int64) (api.Draft, error) {
	if c.person() != nil {
		return api.Draft{}, nil
	}
	a := access{name: row.name, scope: &scope{}, tree: &tree{drive: row.n}}
	if _, err := q.get(`SELECT d.seq, f.path FROM drives d JOIN drafts f ON f.n = d.n WHERE d.n = ?`, []any{row.n}, &a.seq, &a.scope.path); err != nil {
		return api.Draft{}, err
	}
	d, err := q.describe(c, a, row.id)
	when := time.Unix(0, at).UTC()
	d.Dropped, d.Behind = &when, 0
	return d, err
}

func noNesting() error {
	return api.Errorf(api.CodeInvalid, "This is a draft already. Use the drive it belongs to.")
}

func (a *Account) CreateDraft(ctx context.Context, drive string, req api.DraftRequest) (api.Draft, error) {
	var d api.Draft
	err := a.change(ctx, func(t *txn, c caller) error {
		parent, err := t.drive(c, drive)
		if err != nil {
			return err
		}
		if parent.n < 0 {
			return noNesting()
		}
		on, err := t.access(c, parent.n)
		if err != nil {
			return err
		}
		if !on.write {
			return readOnly()
		}
		name, err := cleanLabel("A draft", req.Name)
		if err != nil {
			return err
		}
		if strings.ContainsAny(name, "/\\") {
			return api.Errorf(api.CodeInvalid, "The name of a draft cannot contain slashes.")
		}
		folder, p := on.folder, on.path
		if req.Folder != "" {
			if p, err = names.Clean(req.Folder); err != nil {
				return err
			}
			n, ok, err := on.tree.find(p)
			if err != nil {
				return err
			}
			if !ok || n.Kind != api.Folder || !on.sees(p) {
				return api.Errorf(api.CodeNotFound, "There is no folder %s in %s.", p, parent.name)
			}
			folder = n.ID
		}
		by := creator{Actor: on.actor}
		by.Session = a.session
		if on.actor.Kind != api.DeviceToken {
			if by.Root, err = t.root(c.token.ID); err != nil {
				return err
			}
		}
		if err := t.freeDraftName(c, parent.n, name); err != nil {
			return err
		}
		if err := t.roomForDraft(parent.n, by.Root); err != nil {
			return err
		}
		now := a.s.now().UnixNano()
		id := newID("dft")
		var n int64
		if _, err := t.get(`INSERT INTO drives (id, name, seq, created) VALUES (?, ?, ?, ?) RETURNING n`, []any{id, name, on.seq, now}, &n); err != nil {
			return err
		}
		if err := t.exec(`UPDATE drives SET n = ? WHERE n = ?`, -n, n); err != nil {
			return err
		}
		made, err := json.Marshal(by)
		if err != nil {
			return err
		}
		if err := t.exec(`INSERT INTO drafts (n, parent, seq, folder, path, creator, changed, synced) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, -n, parent.n, on.seq, folder, p, made, now, on.seq); err != nil {
			return err
		}
		in, err := t.access(c, -n)
		if err != nil {
			return err
		}
		d, err = t.describe(c, in, id)
		return err
	})
	return d, err
}

// freeDraftName refuses the name of a draft that the caller sees.
func (t *txn) freeDraftName(c caller, parent int64, name string) error {
	same, err := t.drafts(parent, name)
	if err != nil {
		return err
	}
	for _, d := range same {
		if _, err := t.access(c, d.n); err == nil {
			return api.Errorf(api.CodeExists, "There is already a draft named %s. Choose another name.", name)
		} else if api.CodeOf(err) != api.CodeNotFound {
			return err
		}
	}
	return nil
}

// roomForDraft refuses one more open draft. root is that of the agent that asks,
// or empty for a person.
func (t *txn) roomForDraft(parent int64, root string) error {
	var open, agents, own int
	if _, err := t.get(`SELECT COUNT(*), COUNT(root), COUNT(CASE WHEN root = ? THEN 1 END) FROM
		(SELECT CAST(f.creator AS TEXT) ->> '$.root' AS root FROM drafts f JOIN drives d ON d.n = f.n WHERE f.parent = ? AND d.deleted IS NULL)`,
		[]any{root, parent}, &open, &agents, &own); err != nil {
		return err
	}
	switch {
	case root == "" && open >= maxDrafts:
		return api.Errorf(api.CodeInvalid, "This drive has %d open drafts. Drop some with bonito draft drop.", open)
	case root != "" && own >= maxAgentDrafts:
		return api.Errorf(api.CodeInvalid, "You have %d open drafts here, the most one agent may have. Drop one with bonito draft drop.", own)
	case root != "" && (open >= maxDrafts || agents >= maxDrafts-peopleDrafts):
		return api.Errorf(api.CodeInvalid, "This drive has no room for more drafts of agents. Ask a person to drop some.")
	}
	return nil
}

// drafting runs fn with a draft that the caller may use.
func (a *Account) drafting(ctx context.Context, draft string, fn func(q *conn, c caller, d driveRow, in access) error) error {
	return a.s.read(ctx, func(q *conn) error {
		c, err := a.caller(q)
		if err != nil {
			return err
		}
		d, in, err := q.drafted(c, draft)
		if err != nil {
			return err
		}
		return fn(q, c, d, in)
	})
}

func (q *conn) drafted(c caller, name string) (driveRow, access, error) {
	d, err := q.drive(c, name)
	if err != nil {
		return d, access{}, err
	}
	if d.n > 0 {
		return d, access{}, api.Errorf(api.CodeInvalid, "%s is a drive, not a draft. bonito draft list shows its drafts.", d.name)
	}
	in, err := q.access(c, d.n)
	return d, in, err
}

func (a *Account) ReviewDraft(ctx context.Context, draft string) (api.DraftReview, error) {
	var r api.DraftReview
	err := a.drafting(ctx, draft, func(q *conn, c caller, d driveRow, in access) error {
		var err error
		r, err = a.s.review(q, c, in, d)
		return err
	})
	return r, err
}

// A name can be reused and a restore can bring an old round back. Older
// servers stored only the current round, so start there when Opened is absent.
func (s *Store) draftOpening(q *conn, d driveRow) (int64, string, error) {
	var base, opened int64
	_, err := q.get(`SELECT synced, COALESCE(CAST(creator AS TEXT) ->> '$.opened', CAST(creator AS TEXT) ->> '$.round', 0)
		FROM drafts WHERE n = ?`, []any{d.n}, &base, &opened)
	return base, fmt.Sprintf("%s/%s/%d", s.epoch, d.id, opened), err
}

func (s *Store) review(q *conn, c caller, in access, d driveRow) (api.DraftReview, error) {
	r := api.DraftReview{Changed: []api.DraftChange{}}
	var err error
	if r.Draft, err = q.describe(c, in, d.id); err != nil {
		return r, err
	}
	if r.Base, r.Opening, err = s.draftOpening(q, d); err != nil {
		return r, err
	}
	if mayAccept(c, in) != nil {
		r.Opening = ""
	}
	all, err := q.changed(in)
	if err == nil {
		err = q.countDeleted(in, r.Base, all)
	}
	for _, c := range all {
		if err := in.veilChange(&c.DraftChange); err != nil {
			return r, err
		}
		r.Changed = append(r.Changed, c.DraftChange)
	}
	r.Changes = len(all)
	return r, err
}

func (a *Account) AskDraft(ctx context.Context, draft string, req api.AskRequest) error {
	return a.change(ctx, func(t *txn, c caller) error {
		d, in, err := t.drafted(c, draft)
		if err != nil {
			return err
		}
		f, err := t.fork(d.n)
		if err != nil {
			return err
		}
		parent, granted := c.grant(f.parent)
		if !in.write || !granted || !parent.write {
			return readOnly()
		}
		// A separate grant on the draft may be wider than the one on its drive.
		if _, direct := c.grant(d.n); c.scoped && direct && parent.folder != "" {
			on := c
			on.grants = []grant{parent}
			if _, err := t.draftAccess(on, d.n); err != nil {
				return err
			}
		}
		by, err := t.draftCreator(d.n)
		if err != nil {
			return err
		}
		var root string
		if c.token.Kind != api.DeviceToken {
			if root, err = t.root(c.token.ID); err != nil {
				return err
			}
		}
		if c.user.ID != by.User || root != by.Root || (c.token.Kind == api.DeviceToken) != (by.Kind == api.DeviceToken) {
			return api.Errorf(api.CodeForbidden, "Only the creator of this draft can ask for a review.")
		}
		if req.Seq != in.seq || req.Round != by.Round {
			return api.Errorf(api.CodeStale, "This draft changed. Look at it again before asking for a review.")
		}
		if by.Asked != nil && by.Asked.Seq == in.seq {
			return nil
		}
		if changes, err := t.changed(in); err != nil {
			return err
		} else if len(changes) == 0 {
			return api.Errorf(api.CodeInvalid, "Make a change in this draft before asking for a review.")
		}
		if root == "" {
			var other bool
			if _, err := t.get(`SELECT EXISTS (SELECT 1 FROM members WHERE drive = ? AND user <> ? AND role IN ('owner', 'editor'))`,
				[]any{f.parent, by.User}, &other); err != nil {
				return err
			}
			if !other {
				return api.Errorf(api.CodeInvalid, "Invite another editor or owner before asking for a review.")
			}
		}
		who := c.actor()
		who.Session = a.session
		by.Asked = &api.DraftAsk{By: who, Time: a.s.now().UTC(), Seq: in.seq}
		t.onCommit(func() { a.s.hub.held(f.parent) })
		return t.setDraftCreator(d.n, by)
	})
}

func (q *conn) draftCreator(draft int64) (creator, error) {
	var raw []byte
	var by creator
	if _, err := q.get(`SELECT creator FROM drafts WHERE n = ?`, []any{draft}, &raw); err != nil {
		return by, err
	}
	err := json.Unmarshal(raw, &by)
	return by, err
}

func (t *txn) setDraftCreator(draft int64, by creator) error {
	data, err := json.Marshal(by)
	if err != nil {
		return err
	}
	return t.exec(`UPDATE drafts SET creator = ? WHERE n = ?`, data, draft)
}

// A partial acceptance can advance the review without changing the seq.
// Keep reviews of the remaining files valid across those rounds.
func (s *Store) clearDraftAsk(t *txn, draft int64, sameSeq bool) error {
	by, err := t.draftCreator(draft)
	if err != nil || by.Asked == nil && !sameSeq {
		return err
	}
	if sameSeq {
		if by.Opened == nil {
			by.Opened = new(by.Round)
		}
		by.Round++
	}
	return s.endDraftAsk(t, draft, by)
}

func (s *Store) endDraftAsk(t *txn, draft int64, by creator) error {
	if by.Asked != nil {
		f, err := t.fork(draft)
		if err != nil {
			return err
		}
		t.onCommit(func() { s.hub.held(f.parent) })
		by.Asked = nil
	}
	return t.setDraftCreator(draft, by)
}

func (a *Account) DropDraft(ctx context.Context, draft string) error {
	return a.dropDraft(ctx, draft, false)
}

func (a *Account) DropUnusedDraft(ctx context.Context, draft string) error {
	return a.dropDraft(ctx, draft, true)
}

func (a *Account) dropDraft(ctx context.Context, draft string, unusedOnly bool) error {
	return a.change(ctx, func(t *txn, c caller) error {
		d, in, err := t.drafted(c, draft)
		if err != nil {
			return err
		}
		if !in.write {
			return readOnly()
		}
		f, err := t.fork(d.n)
		if err != nil {
			return err
		}
		g, whole := c.grant(f.parent)
		if whole = whole && g.write; whole && g.folder != "" {
			if whole = f.folder != ""; whole {
				if whole, err = t.tree(f.parent, forever).below(f.folder, g.folder); err != nil {
					return err
				}
			}
		}
		if !whole {
			return api.Errorf(api.CodeForbidden, "This access does not cover all of the draft. Someone who may change everything in it on the drive can drop it.")
		}
		by, err := t.draftCreator(d.n)
		if err != nil {
			return err
		}
		// A draft that was edited then reverted, or explicitly reopened, is
		// still someone's work. Only release the original, untouched snapshot.
		if unusedOnly && (draft != d.id || in.seq != f.seq || by.Round != 0 || by.Asked != nil) {
			return nil
		}
		// End this opening now, even if an older server reopens the draft.
		by.Round++
		by.Opened = nil
		if err := a.s.endDraftAsk(t, d.n, by); err != nil {
			return err
		}
		t.onCommit(a.s.hub.accessChanged)
		return t.exec(`UPDATE drives SET deleted = ? WHERE n = ?`, a.s.now().UnixNano(), d.n)
	})
}

func (a *Account) ReopenDraft(ctx context.Context, draft string) error {
	return a.change(ctx, func(t *txn, c caller) error {
		if err := c.person(); err != nil {
			return err
		}
		var d driveRow
		var parent int64
		ok, err := t.get(`SELECT d.n, d.name, f.parent FROM drives d JOIN drafts f ON f.n = d.n JOIN drives p ON p.n = f.parent AND p.deleted IS NULL WHERE d.id = ? AND d.deleted <> ?`,
			[]any{draft, purging}, &d.n, &d.name, &parent)
		if err != nil {
			return err
		}
		if !ok {
			return api.Errorf(api.CodeNotFound, "There is no dropped draft with this id. bonito draft list --dropped shows them.")
		}
		if on, err := t.access(c, parent); err != nil {
			return noDraft()
		} else if !on.write {
			return readOnly()
		}
		if err := t.freeDraftName(c, parent, d.name); err != nil {
			return err
		}
		if err := t.roomForDraft(parent, ""); err != nil {
			return err
		}
		return t.exec(`UPDATE drives SET deleted = NULL WHERE n = ?`, d.n)
	})
}
